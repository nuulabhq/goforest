package mail

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/textproto"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	hostLabel  = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	headerName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)
)

func clean(s string) bool           { return utf8.ValidString(s) && !strings.ContainsAny(s, "\r\n\x00") }
func validCredential(s string) bool { return s != "" && clean(s) && s == strings.TrimSpace(s) }
func validHost(s string) bool {
	if net.ParseIP(s) != nil {
		return true
	}
	if len(s) > 253 {
		return false
	}
	for _, part := range strings.Split(s, ".") {
		if !hostLabel.MatchString(part) {
			return false
		}
	}
	return true
}

func address(s string) (*mail.Address, error) {
	a, err := mail.ParseAddress(s)
	if err != nil || !clean(s) || !clean(a.Name) || !clean(a.Address) {
		return nil, errors.New("mail: invalid mailbox")
	}
	return a, nil
}

// Parse once so each provider gets its own wire representation of the same
// addresses. Callers must supply one mailbox per entry, including display names.
type envelope struct {
	Message
	from, reply *mail.Address
	to, cc, bcc []*mail.Address
}

func parseMessage(m Message) (envelope, error) {
	e := envelope{Message: m}
	if len(m.To) == 0 {
		return e, errors.New("mail: at least one To recipient is required")
	}
	if !clean(m.Subject) {
		return e, errors.New("mail: invalid subject")
	}
	var err error
	if e.from, err = address(m.From); err != nil {
		return e, err
	}
	if m.ReplyTo != "" {
		if e.reply, err = address(m.ReplyTo); err != nil {
			return e, err
		}
	}
	for i, list := range [][]string{m.To, m.CC, m.BCC} {
		out := make([]*mail.Address, len(list))
		for j, s := range list {
			if out[j], err = address(s); err != nil {
				return e, err
			}
		}
		switch i {
		case 0:
			e.to = out
		case 1:
			e.cc = out
		case 2:
			e.bcc = out
		}
	}
	seen := map[string]bool{}
	for k, v := range m.Headers {
		lower := strings.ToLower(k)
		if seen[lower] || !headerName.MatchString(k) || !clean(v) || strings.HasPrefix(lower, "resent-") || strings.HasPrefix(lower, "content-") {
			return e, errors.New("mail: invalid custom header")
		}
		switch lower {
		case "from", "to", "cc", "bcc", "sender", "subject", "reply-to", "return-path", "date", "mime-version", "x-smtpapi":
			return e, errors.New("mail: reserved custom header")
		}
		seen[lower] = true
	}
	for _, a := range m.Attachments {
		if !clean(a.Filename) || a.Filename == "" || strings.ContainsAny(a.Filename, `/\`) {
			return e, errors.New("mail: invalid attachment filename")
		}
		if a.ContentType != "" {
			typ, _, err := mime.ParseMediaType(a.ContentType)
			if err != nil || !clean(a.ContentType) || !strings.Contains(typ, "/") {
				return e, errors.New("mail: invalid attachment media type")
			}
		}
	}
	return e, nil
}

func (a Attachment) mediaType() string {
	if a.ContentType == "" {
		return "application/octet-stream"
	}
	return a.ContentType
}

func (e envelope) recipients() int { return len(e.to) + len(e.cc) + len(e.bcc) }

// BuildMIME renders a message with a separate SMTP envelope. The returned
// message never contains the BCC list. Invalid addresses or headers yield nil.
func BuildMIME(m Message) []byte {
	e, err := parseMessage(m)
	if err != nil {
		return nil
	}
	return e.mime(false)
}

func (e envelope) mime(includeBCC bool) []byte {
	var b bytes.Buffer
	header := func(k, v string) { fmt.Fprintf(&b, "%s: %s\r\n", k, v) }
	boxes := func(k string, list []*mail.Address) {
		if len(list) == 0 {
			return
		}
		names := make([]string, len(list))
		for i, a := range list {
			names[i] = a.String()
		}
		header(k, strings.Join(names, ",\r\n "))
	}
	header("Date", time.Now().UTC().Format(time.RFC1123Z))
	header("From", e.from.String())
	boxes("To", e.to)
	boxes("Cc", e.cc)
	// Gmail and Graph derive the routing envelope from the submitted MIME.
	if includeBCC {
		boxes("Bcc", e.bcc)
	}
	if e.reply != nil {
		header("Reply-To", e.reply.String())
	}
	header("Subject", mime.QEncoding.Encode("UTF-8", e.Subject))
	header("MIME-Version", "1.0")
	for _, k := range slices.Sorted(maps.Keys(e.Headers)) {
		header(k, e.Headers[k])
	}
	var mixed *multipart.Writer
	if len(e.Attachments) > 0 {
		mixed = multipart.NewWriter(&b)
		header("Content-Type", fmt.Sprintf(`multipart/mixed; boundary="%s"`, mixed.Boundary()))
		b.WriteString("\r\n")
	}
	var textPart = func(w io.Writer, s string) {
		q := quotedprintable.NewWriter(w)
		_, _ = io.WriteString(q, s)
		_ = q.Close()
	}
	var body = mixed
	if e.Text != "" && e.HTML != "" {
		body = multipart.NewWriter(&b)
		alt := fmt.Sprintf(`multipart/alternative; boundary="%s"`, body.Boundary())
		if mixed == nil {
			header("Content-Type", alt)
			b.WriteString("\r\n")
		} else {
			// MIME writers write directly into this buffer, so the inner multipart
			// can emit its boundaries after the outer part's header.
			_, _ = mixed.CreatePart(textproto.MIMEHeader{"Content-Type": {alt}})
		}
	}
	write := func(typ, s string) {
		typ += "; charset=utf-8"
		if body != nil {
			w, _ := body.CreatePart(textproto.MIMEHeader{"Content-Type": {typ}, "Content-Transfer-Encoding": {"quoted-printable"}})
			textPart(w, s)
		} else {
			header("Content-Type", typ)
			header("Content-Transfer-Encoding", "quoted-printable")
			b.WriteString("\r\n")
			textPart(&b, s)
		}
	}
	if e.Text != "" || e.HTML == "" {
		write("text/plain", e.Text)
	}
	if e.HTML != "" {
		write("text/html", e.HTML)
	}
	if body != mixed {
		_ = body.Close()
	}
	if mixed != nil {
		for _, a := range e.Attachments {
			disposition := fmt.Sprintf(`attachment; filename=%q`, a.Filename)
			if !isASCII(a.Filename) {
				disposition = mime.FormatMediaType("attachment", map[string]string{"filename": a.Filename})
			}
			w, _ := mixed.CreatePart(textproto.MIMEHeader{"Content-Type": {a.mediaType()}, "Content-Disposition": {disposition}, "Content-Transfer-Encoding": {"base64"}})
			for line := range slices.Chunk(a.Data, 57) {
				_, _ = io.WriteString(w, base64.StdEncoding.EncodeToString(line)+"\r\n")
			}
		}
		_ = mixed.Close()
	}
	return b.Bytes()
}

func isASCII(s string) bool {
	for _, r := range s {
		if r > 127 {
			return false
		}
	}
	return true
}
