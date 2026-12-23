package storage

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// S3Config configures a zero-dependency pure-Go S3 / Cloudflare R2 / MinIO Disk
// authenticated via AWS Signature Version 4.
type S3Config struct {
	Endpoint        string // e.g. "https://s3.us-east-1.amazonaws.com" or "https://<account>.r2.cloudflarestorage.com"
	Region          string // default "us-east-1"
	Bucket          string
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string // optional STS token
	ForcePathStyle  bool   // true for MinIO / custom endpoints
	HTTPClient      *http.Client
}

// S3Disk implements Disk against any S3-compatible object store using pure Go SigV4.
type S3Disk struct {
	cfg    S3Config
	client *http.Client
}

// NewS3Disk creates a pure-Go S3 / R2 / MinIO Disk.
func NewS3Disk(cfg S3Config) *S3Disk {
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	if cfg.Endpoint == "" {
		cfg.Endpoint = fmt.Sprintf("https://s3.%s.amazonaws.com", cfg.Region)
	}
	cfg.Endpoint = strings.TrimRight(cfg.Endpoint, "/")
	c := cfg.HTTPClient
	if c == nil {
		c = &http.Client{Timeout: 30 * time.Second}
	}
	return &S3Disk{cfg: cfg, client: c}
}

func (s *S3Disk) objectURL(key string) (string, error) {
	u, err := url.Parse(s.cfg.Endpoint)
	if err != nil {
		return "", err
	}
	escapedKey := escapeS3Path(key)
	if s.cfg.ForcePathStyle || strings.Contains(u.Host, "localhost") || strings.Contains(u.Host, "127.0.0.1") {
		u.Path = "/" + s.cfg.Bucket + "/" + escapedKey
		if key == "" {
			u.Path = "/" + s.cfg.Bucket
		}
		return u.String(), nil
	}
	u.Host = s.cfg.Bucket + "." + u.Host
	u.Path = "/" + escapedKey
	return u.String(), nil
}

func escapeS3Path(p string) string {
	if p == "" {
		return ""
	}
	segs := strings.Split(p, "/")
	for i, seg := range segs {
		segs[i] = awsURIEncode(seg)
	}
	return strings.Join(segs, "/")
}

func (s *S3Disk) Put(ctx context.Context, key string, r io.Reader, contentType ...string) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	return s.PutBytes(ctx, key, data, contentType...)
}

func (s *S3Disk) PutBytes(ctx context.Context, key string, data []byte, contentType ...string) error {
	clean, err := cleanKey(key)
	if err != nil {
		return err
	}
	target, err := s.objectURL(clean)
	if err != nil {
		return err
	}
	ct := "application/octet-stream"
	if len(contentType) > 0 && contentType[0] != "" {
		ct = contentType[0]
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, target, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", ct)
	req.ContentLength = int64(len(data))
	s.signRequest(req, sha256Hex(data), time.Now().UTC())

	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("storage: s3 PUT %s HTTP %d: %s", clean, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func (s *S3Disk) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	clean, err := cleanKey(key)
	if err != nil {
		return nil, err
	}
	target, err := s.objectURL(clean)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	s.signRequest(req, emptySHA256, time.Now().UTC())
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		_ = resp.Body.Close()
		return nil, ErrNotFound
	}
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		return nil, fmt.Errorf("storage: s3 GET %s HTTP %d: %s", clean, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return resp.Body, nil
}

func (s *S3Disk) GetBytes(ctx context.Context, key string) ([]byte, error) {
	rc, err := s.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

func (s *S3Disk) Delete(ctx context.Context, key string) error {
	clean, err := cleanKey(key)
	if err != nil {
		return err
	}
	target, err := s.objectURL(clean)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, target, nil)
	if err != nil {
		return err
	}
	s.signRequest(req, emptySHA256, time.Now().UTC())
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotFound {
		return fmt.Errorf("storage: s3 DELETE %s HTTP %d", clean, resp.StatusCode)
	}
	return nil
}

func (s *S3Disk) Exists(ctx context.Context, key string) (bool, error) {
	_, err := s.Stat(ctx, key)
	if err == ErrNotFound {
		return false, nil
	}
	return err == nil, err
}

func (s *S3Disk) Stat(ctx context.Context, key string) (*FileInfo, error) {
	clean, err := cleanKey(key)
	if err != nil {
		return nil, err
	}
	target, err := s.objectURL(clean)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, target, nil)
	if err != nil {
		return nil, err
	}
	s.signRequest(req, emptySHA256, time.Now().UTC())
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNotFound
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("storage: s3 HEAD %s HTTP %d", clean, resp.StatusCode)
	}
	size, _ := strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64)
	mod, _ := http.ParseTime(resp.Header.Get("Last-Modified"))
	return &FileInfo{
		Path:        clean,
		Size:        size,
		ContentType: resp.Header.Get("Content-Type"),
		ModTime:     mod.UTC(),
		ETag:        strings.Trim(resp.Header.Get("ETag"), `"`),
	}, nil
}

type s3ListBucketResult struct {
	Contents []struct {
		Key          string `xml:"Key"`
		Size         int64  `xml:"Size"`
		LastModified string `xml:"LastModified"`
		ETag         string `xml:"ETag"`
	} `xml:"Contents"`
}

func (s *S3Disk) List(ctx context.Context, prefix string) ([]FileInfo, error) {
	base, err := s.objectURL("")
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("list-type", "2")
	if prefix != "" {
		q.Set("prefix", strings.TrimLeft(prefix, "/"))
	}
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	s.signRequest(req, emptySHA256, time.Now().UTC())
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("storage: s3 LIST HTTP %d", resp.StatusCode)
	}
	var parsed s3ListBucketResult
	if err := xml.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, err
	}
	out := make([]FileInfo, 0, len(parsed.Contents))
	for _, item := range parsed.Contents {
		t, _ := time.Parse(time.RFC3339, item.LastModified)
		out = append(out, FileInfo{
			Path:    item.Key,
			Size:    item.Size,
			ModTime: t.UTC(),
			ETag:    strings.Trim(item.ETag, `"`),
		})
	}
	return out, nil
}

// SignedURL generates an AWS SigV4 presigned GET URL valid for ttl.
func (s *S3Disk) SignedURL(ctx context.Context, key string, ttl time.Duration) (string, error) {
	return s.presign(http.MethodGet, key, ttl)
}

// PresignedPutURL generates an AWS SigV4 presigned PUT URL for direct browser/client uploads.
func (s *S3Disk) PresignedPutURL(key string, ttl time.Duration) (string, error) {
	return s.presign(http.MethodPut, key, ttl)
}

func (s *S3Disk) presign(method, key string, ttl time.Duration) (string, error) {
	clean, err := cleanKey(key)
	if err != nil {
		return "", err
	}
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}
	target, err := s.objectURL(clean)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(target)
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, s.cfg.Region)

	q := u.Query()
	q.Set("X-Amz-Algorithm", "AWS4-HMAC-SHA256")
	q.Set("X-Amz-Credential", s.cfg.AccessKeyID+"/"+scope)
	q.Set("X-Amz-Date", amzDate)
	q.Set("X-Amz-Expires", strconv.FormatInt(int64(ttl.Seconds()), 10))
	q.Set("X-Amz-SignedHeaders", "host")
	if s.cfg.SessionToken != "" {
		q.Set("X-Amz-Security-Token", s.cfg.SessionToken)
	}

	canonQuery := canonicalQueryString(q)
	canonHeaders := "host:" + u.Host + "\n"
	canonReq := strings.Join([]string{
		method,
		u.EscapedPath(),
		canonQuery,
		canonHeaders,
		"host",
		"UNSIGNED-PAYLOAD",
	}, "\n")
	strToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		sha256Hex([]byte(canonReq)),
	}, "\n")
	sig := hex.EncodeToString(hmacSHA256(signingKey(s.cfg.SecretAccessKey, dateStamp, s.cfg.Region, "s3"), strToSign))
	u.RawQuery = canonQuery + "&X-Amz-Signature=" + sig
	return u.String(), nil
}

/* ───────────────────────── AWS Signature Version 4 Core ───────────────────────── */

const emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

func (s *S3Disk) signRequest(req *http.Request, payloadHash string, now time.Time) {
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, s.cfg.Region)

	req.Header.Set("Host", req.URL.Host)
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	if s.cfg.SessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", s.cfg.SessionToken)
	}

	signedHeadersList := []string{"host", "x-amz-content-sha256", "x-amz-date"}
	if s.cfg.SessionToken != "" {
		signedHeadersList = append(signedHeadersList, "x-amz-security-token")
	}
	sort.Strings(signedHeadersList)
	var canonHeaders strings.Builder
	for _, h := range signedHeadersList {
		val := req.URL.Host
		if h != "host" {
			val = strings.TrimSpace(req.Header.Get(h))
		}
		canonHeaders.WriteString(h)
		canonHeaders.WriteByte(':')
		canonHeaders.WriteString(val)
		canonHeaders.WriteByte('\n')
	}
	signedHeaders := strings.Join(signedHeadersList, ";")

	canonReq := strings.Join([]string{
		req.Method,
		req.URL.EscapedPath(),
		canonicalQueryString(req.URL.Query()),
		canonHeaders.String(),
		signedHeaders,
		payloadHash,
	}, "\n")

	strToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		sha256Hex([]byte(canonReq)),
	}, "\n")

	sig := hex.EncodeToString(hmacSHA256(signingKey(s.cfg.SecretAccessKey, dateStamp, s.cfg.Region, "s3"), strToSign))
	req.Header.Set("Authorization", fmt.Sprintf(
		"AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		s.cfg.AccessKeyID, scope, signedHeaders, sig,
	))
}

func signingKey(secret, dateStamp, region, service string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+secret), dateStamp)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, service)
	return hmacSHA256(kService, "aws4_request")
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func canonicalQueryString(q url.Values) string {
	if len(q) == 0 {
		return ""
	}
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		vals := append([]string(nil), q[k]...)
		sort.Strings(vals)
		for _, v := range vals {
			parts = append(parts, awsURIEncode(k)+"="+awsURIEncode(v))
		}
	}
	return strings.Join(parts, "&")
}

func awsURIEncode(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
