package mail

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"mime"
	"mime/multipart"
	"net/mail"
	"net/textproto"
	"slices"
	"strings"
)

// Keep HTTP wire formats local to their provider. Zero-length optional fields
// must be omitted, especially recipient arrays and template-only fields.
type object map[string]any

func (o object) text(k, v string) {
	if v != "" {
		o[k] = v
	}
}
func (o object) list(k string, v []object) {
	if len(v) > 0 {
		o[k] = v
	}
}
func (o object) strings(k string, v []string) {
	if len(v) > 0 {
		o[k] = v
	}
}
func (o object) headers(k string, v map[string]string) {
	if len(v) > 0 {
		o[k] = v
	}
}

func named(a *mail.Address, addressKey, nameKey string) object {
	v := object{addressKey: a.Address}
	v.text(nameKey, a.Name)
	return v
}
func people(list []*mail.Address, addressKey, nameKey string) []object {
	out := make([]object, len(list))
	for i, a := range list {
		out[i] = named(a, addressKey, nameKey)
	}
	return out
}

func (e envelope) headerList(name, value string) []object {
	list := make([]object, 0, len(e.Headers))
	for _, k := range slices.Sorted(maps.Keys(e.Headers)) {
		list = append(list, object{name: k, value: e.Headers[k]})
	}
	return list
}
func (e envelope) headersWithReply() map[string]string {
	headers := map[string]string{}
	maps.Copy(headers, e.Headers)
	if e.ReplyTo != "" {
		headers["Reply-To"] = e.ReplyTo
	}
	return headers
}
func (e envelope) files(name, typ, content string) []object {
	out := make([]object, len(e.Attachments))
	for i, a := range e.Attachments {
		out[i] = object{name: a.Filename, content: base64.StdEncoding.EncodeToString(a.Data)}
		if typ != "" {
			out[i][typ] = a.mediaType()
		}
	}
	return out
}

func (d *HTTPDriver) encode(e envelope) ([]byte, string, error) {
	var m object
	switch d.cfg.Provider {
	case "resend":
		m = object{"from": e.From, "to": e.To, "subject": e.Subject}
		m.strings("cc", e.CC)
		m.strings("bcc", e.BCC)
		m.text("reply_to", e.ReplyTo)
		m.text("html", e.HTML)
		m.text("text", e.Text)
		m.headers("headers", e.Headers)
		m.list("attachments", e.files("filename", "content_type", "content"))
	case "mailgun":
		return e.mailgun()
	case "postmark":
		m = object{"From": e.From, "To": strings.Join(e.To, ","), "Subject": e.Subject}
		m.text("Cc", strings.Join(e.CC, ","))
		m.text("Bcc", strings.Join(e.BCC, ","))
		m.text("ReplyTo", e.ReplyTo)
		m.text("TextBody", e.Text)
		m.text("HtmlBody", e.HTML)
		m.list("Headers", e.headerList("Name", "Value"))
		m.list("Attachments", e.files("Name", "ContentType", "Content"))
	case "sendgrid":
		m = e.sendGrid()
	case "brevo":
		m = e.standard("sender", "replyTo")
		m.text("htmlContent", e.HTML)
		m.text("textContent", e.Text)
		m.headers("headers", e.Headers)
		m.list("attachment", e.files("name", "", "content"))
	case "mailersend":
		m = e.standard("from", "reply_to")
		m.text("html", e.HTML)
		m.text("text", e.Text)
		m.list("headers", e.headerList("name", "value"))
		m.list("attachments", e.files("filename", "", "content"))
	case "mailjet":
		m = e.mailjet()
	case "ses":
		m = e.ses()
	case "sparkpost":
		m = e.sparkPost()
	case "smtp2go":
		m = object{"sender": e.From, "to": e.To, "subject": e.Subject, "fastaccept": false}
		m.strings("cc", e.CC)
		m.strings("bcc", e.BCC)
		m.text("html_body", e.HTML)
		m.text("text_body", e.Text)
		e.Headers = e.headersWithReply()
		m.list("custom_headers", e.headerList("header", "value"))
		m.list("attachments", e.files("filename", "mimetype", "fileblob"))
	case "zeptomail":
		m = e.zeptoMail()
	case "mandrill":
		m = e.mandrill(d.cfg.APIKey)
	case "loops":
		if e.recipients() != 1 || e.reply != nil || len(e.Headers)+len(e.Attachments) > 0 {
			return nil, "", errors.New("mail: Loops requires one recipient without custom headers, reply-to or attachments")
		}
		m = object{"transactionalId": d.cfg.TemplateID, "email": e.to[0].Address, "addToAudience": false,
			"dataVariables": object{"subject": e.Subject, "text": e.Text, "html": e.HTML}}
	case "gmail-api":
		m = object{"raw": base64.URLEncoding.EncodeToString(e.mime(true))}
	case "microsoft-graph":
		return []byte(base64.StdEncoding.EncodeToString(e.mime(true))), "text/plain", nil
	default:
		return nil, "", errors.New("mail: provider is unconfigured")
	}
	b, err := json.Marshal(m)
	return b, "application/json", err
}

func (e envelope) standard(from, reply string) object {
	m := object{from: named(e.from, "email", "name"), "to": people(e.to, "email", "name"), "subject": e.Subject}
	m.list("cc", people(e.cc, "email", "name"))
	m.list("bcc", people(e.bcc, "email", "name"))
	if e.reply != nil {
		m[reply] = named(e.reply, "email", "name")
	}
	return m
}
func (e envelope) sendGrid() object {
	m := e.standard("from", "reply_to")
	// Recipients belong to a single personalization. From and reply_to are
	// message attributes and cannot be nested in that personalization.
	recipients := object{}
	for _, k := range []string{"to", "cc", "bcc"} {
		if v, ok := m[k]; ok {
			recipients[k] = v
			delete(m, k)
		}
	}
	m["personalizations"] = []object{recipients}
	var content []object
	if e.Text != "" {
		content = append(content, object{"type": "text/plain", "value": e.Text})
	}
	if e.HTML != "" {
		content = append(content, object{"type": "text/html", "value": e.HTML})
	}
	m["content"] = content
	m.headers("headers", e.Headers)
	m.list("attachments", e.files("filename", "type", "content"))
	return m
}
func (e envelope) mailjet() object {
	m := object{"From": named(e.from, "Email", "Name"), "To": people(e.to, "Email", "Name"), "Subject": e.Subject}
	m.list("Cc", people(e.cc, "Email", "Name"))
	m.list("Bcc", people(e.bcc, "Email", "Name"))
	if e.reply != nil {
		m["ReplyTo"] = named(e.reply, "Email", "Name")
	}
	m.text("TextPart", e.Text)
	m.text("HTMLPart", e.HTML)
	m.headers("Headers", e.Headers)
	m.list("Attachments", e.files("Filename", "ContentType", "Base64Content"))
	return object{"Messages": []object{m}}
}
func (e envelope) ses() object {
	dest := object{"ToAddresses": e.To}
	dest.strings("CcAddresses", e.CC)
	dest.strings("BccAddresses", e.BCC)
	value := func(s string) object { return object{"Charset": "UTF-8", "Data": s} }
	body := object{}
	if e.Text != "" {
		body["Text"] = value(e.Text)
	}
	if e.HTML != "" {
		body["Html"] = value(e.HTML)
	}
	simple := object{"Body": body, "Subject": value(e.Subject)}
	simple.list("Headers", e.headerList("Name", "Value"))
	files := e.files("FileName", "ContentType", "RawContent")
	for _, f := range files {
		f["ContentTransferEncoding"] = "BASE64"
	}
	simple.list("Attachments", files)
	m := object{"Destination": dest, "FromEmailAddress": e.From, "Content": object{"Simple": simple}}
	if e.reply != nil {
		m["ReplyToAddresses"] = []string{e.ReplyTo}
	}
	return m
}

func (e envelope) sparkPost() object {
	// SparkPost generates the To header for each envelope recipient.
	// Override that header so a blind recipient's address is never displayed.
	recipients := make([]object, 0, e.recipients())
	to := strings.Join(e.To, ", ")
	for _, list := range [][]*mail.Address{e.to, e.cc, e.bcc} {
		for _, a := range list {
			recipients = append(recipients, object{"address": object{"email": a.Address, "header_to": to}})
		}
	}
	headers := map[string]string{}
	maps.Copy(headers, e.Headers)
	if len(e.cc) > 0 {
		headers["Cc"] = strings.Join(e.CC, ", ")
	}
	content := object{"from": e.From, "subject": e.Subject}
	content.text("html", e.HTML)
	content.text("text", e.Text)
	content.headers("headers", headers)
	content.text("reply_to", e.ReplyTo)
	content.list("attachments", e.files("name", "type", "data"))
	return object{"recipients": recipients, "content": content,
		"options": object{"transactional": true, "click_tracking": false, "open_tracking": false}}
}
func (e envelope) zeptoMail() object {
	wrap := func(list []*mail.Address) []object {
		rows := people(list, "address", "name")
		for i, a := range rows {
			rows[i] = object{"email_address": a}
		}
		return rows
	}
	m := object{"from": named(e.from, "address", "name"), "subject": e.Subject, "to": wrap(e.to)}
	m.list("cc", wrap(e.cc))
	m.list("bcc", wrap(e.bcc))
	if e.reply != nil {
		m["reply_to"] = []object{named(e.reply, "address", "name")}
	}
	m.text("htmlbody", e.HTML)
	m.text("textbody", e.Text)
	m.headers("mime_headers", e.Headers)
	m.list("attachments", e.files("name", "mime_type", "content"))
	return m
}
func (e envelope) mandrill(key string) object {
	var recipients []object
	for _, part := range []struct {
		kind string
		list []*mail.Address
	}{{"to", e.to}, {"cc", e.cc}, {"bcc", e.bcc}} {
		for _, a := range people(part.list, "email", "name") {
			a["type"] = part.kind
			recipients = append(recipients, a)
		}
	}
	m := object{"to": recipients, "from_email": e.from.Address, "subject": e.Subject, "preserve_recipients": true,
		"track_opens": false, "track_clicks": false, "merge": false}
	m.text("from_name", e.from.Name)
	m.text("text", e.Text)
	m.text("html", e.HTML)
	m.headers("headers", e.headersWithReply())
	m.list("attachments", e.files("name", "type", "content"))
	return object{"key": key, "message": m}
}

func (e envelope) mailgun() ([]byte, string, error) {
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	for _, field := range []struct {
		key    string
		values []string
	}{
		{"from", []string{e.From}}, {"subject", []string{e.Subject}}, {"to", e.To}, {"cc", e.CC}, {"bcc", e.BCC},
	} {
		for _, v := range field.values {
			if err := w.WriteField(field.key, v); err != nil {
				return nil, "", err
			}
		}
	}
	for k, v := range map[string]string{"text": e.Text, "html": e.HTML, "h:Reply-To": e.ReplyTo} {
		if v != "" {
			if err := w.WriteField(k, v); err != nil {
				return nil, "", err
			}
		}
	}
	for k, v := range e.Headers {
		if err := w.WriteField("h:"+k, v); err != nil {
			return nil, "", err
		}
	}
	for _, a := range e.Attachments {
		section, err := w.CreatePart(textproto.MIMEHeader{
			"Content-Disposition": {mime.FormatMediaType("form-data", map[string]string{"name": "attachment", "filename": a.Filename})},
			"Content-Type":        {a.mediaType()},
		})
		if err != nil {
			return nil, "", err
		}
		if _, err = section.Write(a.Data); err != nil {
			return nil, "", err
		}
	}
	if err := w.Close(); err != nil {
		return nil, "", err
	}
	return b.Bytes(), w.FormDataContentType(), nil
}
