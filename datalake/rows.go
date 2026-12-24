// Package datalake provides 100% pure-Go, zero-CGo HTTP/REST wire-protocol
// orm.Executor implementations for every major cloud data warehouse, data lake,
// lakehouse, and edge SQL database:
//
//   - ClickHouse (HTTP JSONCompact)
//   - Snowflake (SQL REST API v2)
//   - Databricks SQL / Delta Lake (Statement Execution API v2.0)
//   - Google BigQuery (REST API v2 jobs.query)
//   - Trino / Presto (HTTP /v1/statement protocol)
//   - AWS Athena (Pure-Go AWS SigV4 StartQueryExecution/GetQueryResults)
//   - Turso / libSQL (Hrana v2 /v2/pipeline)
//   - Cloudflare D1 (REST API /d1/database/{id}/query)
//   - Apache Iceberg REST Catalog (Namespaces, Tables, Snapshots, Metadata)
//
// Every SQL executor implements orm.Executor so Forest ORM's typed QueryBuilder,
// Repositories, Time-Travel, Streaming, Guardrails, and DI work identically.
package datalake

import (
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nuulabhq/goforest/orm"
)

// ErrTransactionsUnsupported is returned by analytical OLAP / data lake HTTP
// engines that do not support multi-statement interactive ACID transactions.
var ErrTransactionsUnsupported = errors.New("datalake: interactive transactions are not supported by this analytical engine")

/* ───────────────────────── Pure-Go ResultSet (orm.Rows / orm.Row) ───────────────────────── */

// ResultSet implements orm.Rows over an in-memory columnar/tabular result fetched
// from any HTTP data warehouse or data lake API.
type ResultSet struct {
	cols []string
	rows [][]any
	idx  int
	err  error
}

// NewResultSet wraps columns and rows as an orm.Rows cursor.
func NewResultSet(cols []string, rows [][]any) *ResultSet {
	return &ResultSet{cols: cols, rows: rows, idx: -1}
}

func (r *ResultSet) Next() bool {
	if r.err != nil {
		return false
	}
	r.idx++
	return r.idx < len(r.rows)
}

func (r *ResultSet) Columns() ([]string, error) {
	return append([]string(nil), r.cols...), r.err
}

func (r *ResultSet) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if r.idx < 0 || r.idx >= len(r.rows) {
		return sql.ErrNoRows
	}
	row := r.rows[r.idx]
	if len(dest) != len(row) {
		return fmt.Errorf("datalake: scan expected %d columns, got %d", len(row), len(dest))
	}
	for i, d := range dest {
		if err := assignValue(d, row[i]); err != nil {
			return fmt.Errorf("datalake: scan column %d (%s): %w", i, colNameAt(r.cols, i), err)
		}
	}
	return nil
}

func (r *ResultSet) Err() error   { return r.err }
func (r *ResultSet) Close() error { return nil }

type singleRow struct {
	rs  *ResultSet
	err error
}

func (sr singleRow) Scan(dest ...any) error {
	if sr.err != nil {
		return sr.err
	}
	if sr.rs == nil || !sr.rs.Next() {
		return sql.ErrNoRows
	}
	return sr.rs.Scan(dest...)
}

func colNameAt(cols []string, i int) string {
	if i >= 0 && i < len(cols) {
		return cols[i]
	}
	return strconv.Itoa(i)
}

func assignValue(dest any, src any) error {
	if dest == nil {
		return errors.New("destination is nil")
	}
	if sc, ok := dest.(sql.Scanner); ok {
		return sc.Scan(src)
	}
	if src == nil {
		rv := reflect.ValueOf(dest)
		if rv.Kind() == reflect.Pointer && !rv.IsNil() {
			rv.Elem().SetZero()
		}
		return nil
	}

	// Unwrap json.Number cleanly.
	if jn, ok := src.(json.Number); ok {
		if iv, err := jn.Int64(); err == nil {
			src = iv
		} else if fv, err := jn.Float64(); err == nil {
			src = fv
		} else {
			src = jn.String()
		}
	}

	switch d := dest.(type) {
	case *any:
		*d = src
		return nil
	case *string:
		*d = toString(src)
		return nil
	case *[]byte:
		switch v := src.(type) {
		case []byte:
			*d = append([]byte(nil), v...)
		case string:
			*d = []byte(v)
		default:
			b, err := json.Marshal(v)
			if err != nil {
				return err
			}
			*d = b
		}
		return nil
	case *bool:
		b, err := toBool(src)
		if err != nil {
			return err
		}
		*d = b
		return nil
	case *int:
		n, err := toInt64(src)
		if err != nil {
			return err
		}
		*d = int(n)
		return nil
	case *int32:
		n, err := toInt64(src)
		if err != nil {
			return err
		}
		*d = int32(n)
		return nil
	case *int64:
		n, err := toInt64(src)
		if err != nil {
			return err
		}
		*d = n
		return nil
	case *uint64:
		n, err := toInt64(src)
		if err != nil {
			return err
		}
		*d = uint64(n)
		return nil
	case *float32:
		f, err := toFloat64(src)
		if err != nil {
			return err
		}
		*d = float32(f)
		return nil
	case *float64:
		f, err := toFloat64(src)
		if err != nil {
			return err
		}
		*d = f
		return nil
	case *time.Time:
		t, err := toTime(src)
		if err != nil {
			return err
		}
		*d = t
		return nil
	}

	rv := reflect.ValueOf(dest)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return fmt.Errorf("destination %T must be a non-nil pointer", dest)
	}
	elem := rv.Elem()
	// Pointer-to-pointer (nullable fields like *string, *time.Time, *int64).
	if elem.Kind() == reflect.Pointer {
		inner := reflect.New(elem.Type().Elem())
		if err := assignValue(inner.Interface(), src); err != nil {
			return err
		}
		elem.Set(inner)
		return nil
	}
	sv := reflect.ValueOf(src)
	if sv.Type().AssignableTo(elem.Type()) {
		elem.Set(sv)
		return nil
	}
	if sv.Type().ConvertibleTo(elem.Type()) {
		elem.Set(sv.Convert(elem.Type()))
		return nil
	}
	// Fallback JSON decode for structs/maps/slices (JSON/VARIANT columns).
	var raw []byte
	switch v := src.(type) {
	case string:
		raw = []byte(v)
	case []byte:
		raw = v
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		raw = b
	}
	return json.Unmarshal(raw, dest)
}

func toString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []byte:
		return string(x)
	case fmt.Stringer:
		return x.String()
	default:
		return fmt.Sprintf("%v", v)
	}
}

func toBool(v any) (bool, error) {
	switch x := v.(type) {
	case bool:
		return x, nil
	case int:
		return x != 0, nil
	case int64:
		return x != 0, nil
	case float64:
		return x != 0, nil
	case string:
		return strconv.ParseBool(strings.TrimSpace(x))
	default:
		return false, fmt.Errorf("cannot convert %T to bool", v)
	}
}

func toInt64(v any) (int64, error) {
	switch x := v.(type) {
	case int:
		return int64(x), nil
	case int32:
		return int64(x), nil
	case int64:
		return x, nil
	case uint64:
		return int64(x), nil
	case float32:
		return int64(x), nil
	case float64:
		return int64(x), nil
	case bool:
		if x {
			return 1, nil
		}
		return 0, nil
	case string:
		s := strings.TrimSpace(x)
		if i, err := strconv.ParseInt(s, 10, 64); err == nil {
			return i, nil
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return 0, err
		}
		return int64(f), nil
	default:
		return 0, fmt.Errorf("cannot convert %T to int64", v)
	}
}

func toFloat64(v any) (float64, error) {
	switch x := v.(type) {
	case float64:
		return x, nil
	case float32:
		return float64(x), nil
	case int:
		return float64(x), nil
	case int64:
		return float64(x), nil
	case string:
		return strconv.ParseFloat(strings.TrimSpace(x), 64)
	default:
		return 0, fmt.Errorf("cannot convert %T to float64", v)
	}
}

func toTime(v any) (time.Time, error) {
	switch x := v.(type) {
	case time.Time:
		return x, nil
	case float64:
		sec, frac := int64(x), x-float64(int64(x))
		return time.Unix(sec, int64(frac*1e9)).UTC(), nil
	case int64:
		return time.Unix(x, 0).UTC(), nil
	case string:
		s := strings.TrimSpace(x)
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			sec := int64(f)
			return time.Unix(sec, int64((f-float64(sec))*1e9)).UTC(), nil
		}
		for _, layout := range []string{
			time.RFC3339Nano,
			time.RFC3339,
			"2006-01-02 15:04:05.999999999Z07:00",
			"2006-01-02 15:04:05.999999",
			"2006-01-02 15:04:05",
			"2006-01-02",
		} {
			if t, err := time.Parse(layout, s); err == nil {
				return t.UTC(), nil
			}
		}
		return time.Time{}, fmt.Errorf("cannot parse time %q", s)
	default:
		return time.Time{}, fmt.Errorf("cannot convert %T to time.Time", v)
	}
}

/* ───────────────────────── Safe Parameter Interpolation & HTTP Helpers ───────────────────────── */

// InterpolateSQL safely binds `?` (or `$N`) placeholders into SQL literals for
// analytical HTTP endpoints that accept raw SQL statements without wire-level
// parameter binding (e.g., ClickHouse HTTP, Trino, Athena).
func InterpolateSQL(query string, args []any) string {
	if len(args) == 0 {
		return query
	}
	var b strings.Builder
	b.Grow(len(query) + len(args)*12)
	argIdx := 0
	inQuote := false
	for i := 0; i < len(query); i++ {
		ch := query[i]
		if ch == '\'' {
			b.WriteByte(ch)
			if inQuote && i+1 < len(query) && query[i+1] == '\'' {
				i++
				b.WriteByte(query[i])
				continue
			}
			inQuote = !inQuote
			continue
		}
		if !inQuote && ch == '?' && argIdx < len(args) {
			b.WriteString(formatSQLLiteral(args[argIdx]))
			argIdx++
			continue
		}
		if !inQuote && ch == '$' && i+1 < len(query) && query[i+1] >= '1' && query[i+1] <= '9' {
			j := i + 1
			for j < len(query) && query[j] >= '0' && query[j] <= '9' {
				j++
			}
			if pos, err := strconv.Atoi(query[i+1 : j]); err == nil && pos >= 1 && pos <= len(args) {
				b.WriteString(formatSQLLiteral(args[pos-1]))
				i = j - 1
				continue
			}
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func formatSQLLiteral(v any) string {
	if v == nil {
		return "NULL"
	}
	switch x := v.(type) {
	case bool:
		if x {
			return "TRUE"
		}
		return "FALSE"
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return fmt.Sprintf("%d", x)
	case float32, float64:
		return fmt.Sprintf("%g", x)
	case time.Time:
		return "'" + x.UTC().Format(time.RFC3339Nano) + "'"
	case []byte:
		return "'" + strings.ReplaceAll(string(x), "'", "''") + "'"
	case string:
		return "'" + strings.ReplaceAll(x, "'", "''") + "'"
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return "'" + strings.ReplaceAll(fmt.Sprintf("%v", x), "'", "''") + "'"
		}
		return "'" + strings.ReplaceAll(string(b), "'", "''") + "'"
	}
}

func defaultHTTPClient(c *http.Client) *http.Client {
	if c != nil {
		return c
	}
	return &http.Client{Timeout: 60 * time.Second}
}

func readBodyLimited(r io.Reader) ([]byte, error) {
	return io.ReadAll(io.LimitReader(r, 64<<20)) // 64 MiB safety cap
}

/* ───────────────────────── Pure-Go AWS SigV4 Signer ───────────────────────── */

// signAWSv4 signs req with AWS Signature Version 4 (zero external SDK deps).
func signAWSv4(req *http.Request, body []byte, accessKey, secretKey, sessionToken, region, service string, now time.Time) {
	if region == "" {
		region = "us-east-1"
	}
	amzDate := now.UTC().Format("20060102T150405Z")
	dateStamp := now.UTC().Format("20060102")
	payloadHash := sha256Hex(body)

	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	if sessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", sessionToken)
	}
	if req.Host == "" {
		req.Host = req.URL.Host
	}

	signedHeaderNames := []string{"host", "x-amz-content-sha256", "x-amz-date"}
	if req.Header.Get("X-Amz-Target") != "" {
		signedHeaderNames = append(signedHeaderNames, "x-amz-target")
	}
	if sessionToken != "" {
		signedHeaderNames = append(signedHeaderNames, "x-amz-security-token")
	}
	sort.Strings(signedHeaderNames)

	var canonHdrs strings.Builder
	for _, h := range signedHeaderNames {
		var val string
		if h == "host" {
			val = req.Host
		} else {
			val = strings.TrimSpace(req.Header.Get(h))
		}
		canonHdrs.WriteString(h)
		canonHdrs.WriteByte(':')
		canonHdrs.WriteString(val)
		canonHdrs.WriteByte('\n')
	}
	signedHeaders := strings.Join(signedHeaderNames, ";")

	canonPath := req.URL.EscapedPath()
	if canonPath == "" {
		canonPath = "/"
	}
	canonQuery := canonicalQuery(req.URL.Query())
	canonReq := strings.Join([]string{
		req.Method,
		canonPath,
		canonQuery,
		canonHdrs.String(),
		signedHeaders,
		payloadHash,
	}, "\n")

	scope := fmt.Sprintf("%s/%s/%s/aws4_request", dateStamp, region, service)
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		sha256Hex([]byte(canonReq)),
	}, "\n")

	kDate := hmacSHA256([]byte("AWS4"+secretKey), dateStamp)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, service)
	kSigning := hmacSHA256(kService, "aws4_request")
	signature := hex.EncodeToString(hmacSHA256(kSigning, stringToSign))

	authHeader := fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		accessKey, scope, signedHeaders, signature)
	req.Header.Set("Authorization", authHeader)
}

func canonicalQuery(q url.Values) string {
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
			parts = append(parts, url.QueryEscape(k)+"="+url.QueryEscape(v))
		}
	}
	return strings.Join(parts, "&")
}

func sha256Hex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	_, _ = m.Write([]byte(data))
	return m.Sum(nil)
}

func basicAuthHeader(user, pass string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
}

// OpenEngine is a convenience wrapper returning an *orm.Engine for any Executor + Dialect.
func OpenEngine(exec orm.Executor, dialect orm.Dialect, opts ...orm.EngineOption) *orm.Engine {
	return orm.New(exec, dialect, opts...)
}
