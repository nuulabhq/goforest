package nosql

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

func httpClient(c *http.Client) *http.Client {
	if c != nil {
		return c
	}
	return &http.Client{Timeout: 30 * time.Second}
}

/* ───────────────────────── 3. AWS DynamoDB (Pure-Go SigV4) ───────────────────────── */

// DynamoDBConfig configures the pure-Go AWS DynamoDB Store (zero AWS SDK deps).
type DynamoDBConfig struct {
	Endpoint        string // defaults to "https://dynamodb.<Region>.amazonaws.com"
	Region          string // default "us-east-1"
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string
	PKAttr          string // primary key attribute name (default "id")
	HTTPClient      *http.Client
}

// DynamoDBStore implements nosql.Store over AWS DynamoDB's JSON-RPC SigV4 API.
type DynamoDBStore struct {
	cfg    DynamoDBConfig
	client *http.Client
}

// NewDynamoDB creates a pure-Go AWS DynamoDB nosql.Store.
func NewDynamoDB(cfg DynamoDBConfig) *DynamoDBStore {
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	if cfg.Endpoint == "" {
		cfg.Endpoint = fmt.Sprintf("https://dynamodb.%s.amazonaws.com", cfg.Region)
	}
	if cfg.PKAttr == "" {
		cfg.PKAttr = "id"
	}
	return &DynamoDBStore{cfg: cfg, client: httpClient(cfg.HTTPClient)}
}

func (d *DynamoDBStore) rpc(ctx context.Context, op string, payload any, out any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.cfg.Endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-amz-json-1.0")
	req.Header.Set("X-Amz-Target", "DynamoDB_20120810."+op)
	signSigV4(req, raw, d.cfg.AccessKeyID, d.cfg.SecretAccessKey, d.cfg.SessionToken, d.cfg.Region, "dynamodb", time.Now())

	resp, err := d.client.Do(req)
	if err != nil {
		return fmt.Errorf("dynamodb.%s: %w", op, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("dynamodb.%s HTTP %d: %s", op, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if out != nil {
		return json.Unmarshal(body, out)
	}
	return nil
}

func (d *DynamoDBStore) Put(ctx context.Context, table, id string, doc Document) error {
	item := make(map[string]any, len(doc)+1)
	for k, v := range doc {
		item[k] = toDynamoAttr(v)
	}
	item[d.cfg.PKAttr] = map[string]any{"S": id}
	return d.rpc(ctx, "PutItem", map[string]any{"TableName": table, "Item": item}, nil)
}

func (d *DynamoDBStore) Get(ctx context.Context, table, id string) (Document, error) {
	var resp struct {
		Item map[string]map[string]any `json:"Item"`
	}
	err := d.rpc(ctx, "GetItem", map[string]any{
		"TableName": table,
		"Key":       map[string]any{d.cfg.PKAttr: map[string]any{"S": id}},
	}, &resp)
	if err != nil {
		return nil, err
	}
	if len(resp.Item) == 0 {
		return nil, ErrNotFound
	}
	return fromDynamoItem(resp.Item), nil
}

func (d *DynamoDBStore) Delete(ctx context.Context, table, id string) error {
	return d.rpc(ctx, "DeleteItem", map[string]any{
		"TableName": table,
		"Key":       map[string]any{d.cfg.PKAttr: map[string]any{"S": id}},
	}, nil)
}

func (d *DynamoDBStore) Find(ctx context.Context, table string, q Query) ([]Document, error) {
	scan := q
	if q.SortBy != "" {
		// A later scan page may contain the first result in the requested order.
		scan.Offset, scan.Limit = 0, 0
	}
	var out []Document
	if err := d.scan(ctx, table, scan, func(doc Document) { out = append(out, doc) }); err != nil {
		return nil, err
	}
	if q.SortBy != "" {
		sortDocs(out, q.SortBy, q.SortDesc)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		out = slicePage(out, q.Offset, q.Limit)
	}
	return out, nil
}

func (d *DynamoDBStore) Count(ctx context.Context, table string, filter map[string]any) (int64, error) {
	var count int64
	if err := d.scan(ctx, table, Query{Filter: filter}, func(Document) { count++ }); err != nil {
		return 0, err
	}
	return count, nil
}

// scan visits matching documents in scan order, applying offset and limit across responses.
func (d *DynamoDBStore) scan(ctx context.Context, table string, q Query, visit func(Document)) error {
	req := map[string]any{"TableName": table}
	seen := make(map[string]struct{})
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if q.Limit > 0 {
			// Scan limits evaluated items. Recalculate from the matches still needed.
			req["Limit"] = min(math.MaxInt32, uint64(q.Limit)+uint64(max(q.Offset, 0)))
		}
		var page struct {
			Items            []map[string]map[string]any
			LastEvaluatedKey map[string]map[string]string
		}
		if err := d.rpc(ctx, "Scan", req, &page); err != nil {
			return err
		}
		if len(page.LastEvaluatedKey) != 0 {
			// Canonicalize compound keys so a change in JSON field order cannot hide a cycle.
			key, err := json.Marshal(page.LastEvaluatedKey)
			if err != nil {
				return err
			}
			if _, repeated := seen[string(key)]; repeated {
				return fmt.Errorf("dynamodb.Scan: repeated LastEvaluatedKey")
			}
			seen[string(key)] = struct{}{}
			req["ExclusiveStartKey"] = page.LastEvaluatedKey
		}
		for _, item := range page.Items {
			if err := ctx.Err(); err != nil {
				return err
			}
			doc := fromDynamoItem(item)
			if !matchesFilter(doc, q.Filter) {
				continue
			}
			if q.Offset > 0 {
				q.Offset--
				continue
			}
			visit(doc)
			if q.Limit > 0 {
				q.Limit--
				if q.Limit == 0 {
					return nil
				}
			}
		}
		if len(page.LastEvaluatedKey) == 0 {
			return ctx.Err()
		}
	}
}

func (d *DynamoDBStore) Close() error { return nil }

func toDynamoAttr(v any) map[string]any {
	if v == nil {
		return map[string]any{"NULL": true}
	}
	switch x := v.(type) {
	case string:
		return map[string]any{"S": x}
	case bool:
		return map[string]any{"BOOL": x}
	case float64:
		return map[string]any{"N": strconv.FormatFloat(x, 'f', -1, 64)}
	case int:
		return map[string]any{"N": strconv.Itoa(x)}
	case int64:
		return map[string]any{"N": strconv.FormatInt(x, 10)}
	case []any:
		list := make([]any, len(x))
		for i, item := range x {
			list[i] = toDynamoAttr(item)
		}
		return map[string]any{"L": list}
	case map[string]any:
		m := make(map[string]any, len(x))
		for k, val := range x {
			m[k] = toDynamoAttr(val)
		}
		return map[string]any{"M": m}
	default:
		return map[string]any{"S": fmt.Sprintf("%v", v)}
	}
}

func fromDynamoAttr(av map[string]any) any {
	if s, ok := av["S"]; ok {
		return s
	}
	if n, ok := av["N"].(string); ok {
		if i, err := strconv.ParseInt(n, 10, 64); err == nil {
			return i
		}
		if f, err := strconv.ParseFloat(n, 64); err == nil {
			return f
		}
		return n
	}
	if b, ok := av["BOOL"]; ok {
		return b
	}
	if _, ok := av["NULL"]; ok {
		return nil
	}
	if m, ok := av["M"].(map[string]any); ok {
		out := make(map[string]any, len(m))
		for k, val := range m {
			if sub, ok := val.(map[string]any); ok {
				out[k] = fromDynamoAttr(sub)
			}
		}
		return out
	}
	if l, ok := av["L"].([]any); ok {
		out := make([]any, len(l))
		for i, item := range l {
			if sub, ok := item.(map[string]any); ok {
				out[i] = fromDynamoAttr(sub)
			}
		}
		return out
	}
	return nil
}

func fromDynamoItem(item map[string]map[string]any) Document {
	doc := make(Document, len(item))
	for k, av := range item {
		doc[k] = fromDynamoAttr(av)
	}
	return doc
}

/* ───────────────────────── 4. Elasticsearch / OpenSearch REST Store ───────────────────────── */

// ElasticsearchConfig configures the pure-Go Elasticsearch & OpenSearch Store.
type ElasticsearchConfig struct {
	Endpoint   string // e.g. "http://localhost:9200"
	Username   string
	Password   string
	APIKey     string // optional ApiKey auth header
	HTTPClient *http.Client
}

// ElasticsearchStore implements nosql.Store over Elasticsearch / OpenSearch REST APIs.
type ElasticsearchStore struct {
	cfg    ElasticsearchConfig
	client *http.Client
}

// NewElasticsearch creates a pure-Go Elasticsearch / OpenSearch nosql.Store.
func NewElasticsearch(cfg ElasticsearchConfig) *ElasticsearchStore {
	return &ElasticsearchStore{cfg: cfg, client: httpClient(cfg.HTTPClient)}
}

func (e *ElasticsearchStore) do(ctx context.Context, method, path string, in, out any) (int, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(e.cfg.Endpoint, "/")+path, body)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if e.cfg.APIKey != "" {
		req.Header.Set("Authorization", "ApiKey "+e.cfg.APIKey)
	} else if e.cfg.Username != "" {
		req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(e.cfg.Username+":"+e.cfg.Password)))
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("elasticsearch: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	rb, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return resp.StatusCode, err
	}
	if resp.StatusCode == http.StatusNotFound {
		return resp.StatusCode, ErrNotFound
	}
	if resp.StatusCode >= 400 {
		return resp.StatusCode, fmt.Errorf("elasticsearch: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(rb)))
	}
	if out != nil && len(bytes.TrimSpace(rb)) > 0 {
		return resp.StatusCode, json.Unmarshal(rb, out)
	}
	return resp.StatusCode, nil
}

func (e *ElasticsearchStore) Put(ctx context.Context, index, id string, doc Document) error {
	_, err := e.do(ctx, http.MethodPut, fmt.Sprintf("/%s/_doc/%s", url.PathEscape(index), url.PathEscape(id)), doc, nil)
	return err
}

func (e *ElasticsearchStore) Get(ctx context.Context, index, id string) (Document, error) {
	var resp struct {
		Found  bool     `json:"found"`
		Source Document `json:"_source"`
	}
	_, err := e.do(ctx, http.MethodGet, fmt.Sprintf("/%s/_doc/%s", url.PathEscape(index), url.PathEscape(id)), nil, &resp)
	if err != nil {
		return nil, err
	}
	if !resp.Found {
		return nil, ErrNotFound
	}
	return resp.Source, nil
}

func (e *ElasticsearchStore) Delete(ctx context.Context, index, id string) error {
	_, err := e.do(ctx, http.MethodDelete, fmt.Sprintf("/%s/_doc/%s", url.PathEscape(index), url.PathEscape(id)), nil, nil)
	if err == ErrNotFound {
		return nil
	}
	return err
}

func (e *ElasticsearchStore) Find(ctx context.Context, index string, q Query) ([]Document, error) {
	var must []map[string]any
	for k, v := range q.Filter {
		must = append(must, map[string]any{"term": map[string]any{k: v}})
	}
	searchReq := map[string]any{}
	if len(must) > 0 {
		searchReq["query"] = map[string]any{"bool": map[string]any{"must": must}}
	} else {
		searchReq["query"] = map[string]any{"match_all": map[string]any{}}
	}
	if q.Limit > 0 {
		searchReq["size"] = q.Limit
	}
	if q.Offset > 0 {
		searchReq["from"] = q.Offset
	}
	if q.SortBy != "" {
		dir := "asc"
		if q.SortDesc {
			dir = "desc"
		}
		searchReq["sort"] = []map[string]any{{q.SortBy: map[string]string{"order": dir}}}
	}

	var resp struct {
		Hits struct {
			Hits []struct {
				Source Document `json:"_source"`
			} `json:"hits"`
		} `json:"hits"`
	}
	if _, err := e.do(ctx, http.MethodPost, fmt.Sprintf("/%s/_search", url.PathEscape(index)), searchReq, &resp); err != nil {
		return nil, err
	}
	out := make([]Document, len(resp.Hits.Hits))
	for i, h := range resp.Hits.Hits {
		out[i] = h.Source
	}
	return out, nil
}

func (e *ElasticsearchStore) Count(ctx context.Context, index string, filter map[string]any) (int64, error) {
	var resp struct {
		Count int64 `json:"count"`
	}
	body := map[string]any{}
	if len(filter) > 0 {
		var must []map[string]any
		for k, v := range filter {
			must = append(must, map[string]any{"term": map[string]any{k: v}})
		}
		body["query"] = map[string]any{"bool": map[string]any{"must": must}}
	}
	if _, err := e.do(ctx, http.MethodPost, fmt.Sprintf("/%s/_count", url.PathEscape(index)), body, &resp); err != nil {
		return 0, err
	}
	return resp.Count, nil
}

func (e *ElasticsearchStore) Close() error { return nil }

/* ───────────────────────── 5. Google Cloud Firestore REST v1 Store ───────────────────────── */

// FirestoreConfig configures the pure-Go Google Cloud Firestore REST v1 Store.
type FirestoreConfig struct {
	Endpoint    string // defaults to "https://firestore.googleapis.com"
	ProjectID   string
	DatabaseID  string // defaults to "(default)"
	AccessToken string
	HTTPClient  *http.Client
}

// FirestoreStore implements nosql.Store over Google Cloud Firestore's REST v1 API.
type FirestoreStore struct {
	base   string
	token  string
	client *http.Client
}

// NewFirestore creates a pure-Go Google Cloud Firestore nosql.Store.
func NewFirestore(cfg FirestoreConfig) *FirestoreStore {
	ep := cfg.Endpoint
	if ep == "" {
		ep = "https://firestore.googleapis.com"
	}
	db := cfg.DatabaseID
	if db == "" {
		db = "(default)"
	}
	base := fmt.Sprintf("%s/v1/projects/%s/databases/%s/documents",
		strings.TrimRight(ep, "/"), url.PathEscape(cfg.ProjectID), url.PathEscape(db))
	return &FirestoreStore{base: base, token: cfg.AccessToken, client: httpClient(cfg.HTTPClient)}
}

func (f *FirestoreStore) do(ctx context.Context, method, fullURL string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if f.token != "" {
		req.Header.Set("Authorization", "Bearer "+f.token)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return fmt.Errorf("firestore: %s: %w", method, err)
	}
	defer resp.Body.Close()
	rb, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusNotFound {
		return ErrNotFound
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("firestore: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(rb)))
	}
	if out != nil && len(bytes.TrimSpace(rb)) > 0 {
		return json.Unmarshal(rb, out)
	}
	return nil
}

func (f *FirestoreStore) Put(ctx context.Context, collection, id string, doc Document) error {
	fields := make(map[string]any, len(doc))
	for k, v := range doc {
		fields[k] = toFirestoreVal(v)
	}
	u := fmt.Sprintf("%s/%s/%s", f.base, url.PathEscape(collection), url.PathEscape(id))
	return f.do(ctx, http.MethodPatch, u, map[string]any{"fields": fields}, nil)
}

func (f *FirestoreStore) Get(ctx context.Context, collection, id string) (Document, error) {
	var resp struct {
		Fields map[string]map[string]any `json:"fields"`
	}
	u := fmt.Sprintf("%s/%s/%s", f.base, url.PathEscape(collection), url.PathEscape(id))
	if err := f.do(ctx, http.MethodGet, u, nil, &resp); err != nil {
		return nil, err
	}
	return fromFirestoreFields(resp.Fields), nil
}

func (f *FirestoreStore) Delete(ctx context.Context, collection, id string) error {
	u := fmt.Sprintf("%s/%s/%s", f.base, url.PathEscape(collection), url.PathEscape(id))
	err := f.do(ctx, http.MethodDelete, u, nil, nil)
	if err == ErrNotFound {
		return nil
	}
	return err
}

func (f *FirestoreStore) Find(ctx context.Context, collection string, q Query) ([]Document, error) {
	sq := map[string]any{
		"from": []map[string]string{{"collectionId": collection}},
	}
	if q.Limit > 0 {
		sq["limit"] = q.Limit
	}
	if q.Offset > 0 {
		sq["offset"] = q.Offset
	}
	var resp []struct {
		Document *struct {
			Fields map[string]map[string]any `json:"fields"`
		} `json:"document"`
	}
	if err := f.do(ctx, http.MethodPost, f.base+":runQuery", map[string]any{"structuredQuery": sq}, &resp); err != nil {
		return nil, err
	}
	var out []Document
	for _, item := range resp {
		if item.Document != nil {
			doc := fromFirestoreFields(item.Document.Fields)
			if matchesFilter(doc, q.Filter) {
				out = append(out, doc)
			}
		}
	}
	sortDocs(out, q.SortBy, q.SortDesc)
	return out, nil
}

func (f *FirestoreStore) Count(ctx context.Context, collection string, filter map[string]any) (int64, error) {
	docs, err := f.Find(ctx, collection, Query{Filter: filter})
	return int64(len(docs)), err
}

func (f *FirestoreStore) Close() error { return nil }

func toFirestoreVal(v any) map[string]any {
	if v == nil {
		return map[string]any{"nullValue": nil}
	}
	switch x := v.(type) {
	case string:
		return map[string]any{"stringValue": x}
	case bool:
		return map[string]any{"booleanValue": x}
	case int:
		return map[string]any{"integerValue": strconv.Itoa(x)}
	case int64:
		return map[string]any{"integerValue": strconv.FormatInt(x, 10)}
	case float64:
		return map[string]any{"doubleValue": x}
	default:
		return map[string]any{"stringValue": fmt.Sprintf("%v", v)}
	}
}

func fromFirestoreFields(fields map[string]map[string]any) Document {
	doc := make(Document, len(fields))
	for k, fv := range fields {
		if s, ok := fv["stringValue"]; ok {
			doc[k] = s
		} else if b, ok := fv["booleanValue"]; ok {
			doc[k] = b
		} else if iv, ok := fv["integerValue"].(string); ok {
			if n, err := strconv.ParseInt(iv, 10, 64); err == nil {
				doc[k] = n
			} else {
				doc[k] = iv
			}
		} else if d, ok := fv["doubleValue"]; ok {
			doc[k] = d
		}
	}
	return doc
}

/* ───────────────────────── 6. Apache CouchDB / Cloudant REST Store ───────────────────────── */

// CouchDBConfig configures the pure-Go CouchDB / IBM Cloudant nosql.Store.
type CouchDBConfig struct {
	Endpoint   string // e.g. "http://localhost:5984"
	Username   string
	Password   string
	HTTPClient *http.Client
}

// CouchDBStore implements nosql.Store over CouchDB's REST & Mango _find API.
type CouchDBStore struct {
	cfg    CouchDBConfig
	client *http.Client
}

// NewCouchDB creates a pure-Go CouchDB / Cloudant nosql.Store.
func NewCouchDB(cfg CouchDBConfig) *CouchDBStore {
	return &CouchDBStore{cfg: cfg, client: httpClient(cfg.HTTPClient)}
}

func (c *CouchDBStore) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.cfg.Endpoint, "/")+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.cfg.Username != "" {
		req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(c.cfg.Username+":"+c.cfg.Password)))
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("couchdb: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	rb, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusNotFound {
		return ErrNotFound
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("couchdb: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(rb)))
	}
	if out != nil && len(bytes.TrimSpace(rb)) > 0 {
		return json.Unmarshal(rb, out)
	}
	return nil
}

func (c *CouchDBStore) Put(ctx context.Context, db, id string, doc Document) error {
	payload := make(Document, len(doc)+1)
	for k, v := range doc {
		payload[k] = v
	}
	payload["_id"] = id
	return c.do(ctx, http.MethodPut, fmt.Sprintf("/%s/%s", url.PathEscape(db), url.PathEscape(id)), payload, nil)
}

func (c *CouchDBStore) Get(ctx context.Context, db, id string) (Document, error) {
	var doc Document
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/%s/%s", url.PathEscape(db), url.PathEscape(id)), nil, &doc); err != nil {
		return nil, err
	}
	return doc, nil
}

func (c *CouchDBStore) Delete(ctx context.Context, db, id string) error {
	existing, err := c.Get(ctx, db, id)
	if err == ErrNotFound {
		return nil
	}
	if err != nil {
		return err
	}
	rev, _ := existing["_rev"].(string)
	return c.do(ctx, http.MethodDelete, fmt.Sprintf("/%s/%s?rev=%s", url.PathEscape(db), url.PathEscape(id), url.QueryEscape(rev)), nil, nil)
}

func (c *CouchDBStore) Find(ctx context.Context, db string, q Query) ([]Document, error) {
	selector := q.Filter
	if selector == nil {
		selector = map[string]any{}
	}
	mango := map[string]any{"selector": selector}
	if q.Limit > 0 {
		mango["limit"] = q.Limit
	}
	if q.Offset > 0 {
		mango["skip"] = q.Offset
	}
	var resp struct {
		Docs []Document `json:"docs"`
	}
	if err := c.do(ctx, http.MethodPost, fmt.Sprintf("/%s/_find", url.PathEscape(db)), mango, &resp); err != nil {
		return nil, err
	}
	sortDocs(resp.Docs, q.SortBy, q.SortDesc)
	return resp.Docs, nil
}

func (c *CouchDBStore) Count(ctx context.Context, db string, filter map[string]any) (int64, error) {
	docs, err := c.Find(ctx, db, Query{Filter: filter})
	return int64(len(docs)), err
}

func (c *CouchDBStore) Close() error { return nil }

/* ───────────────────────── 7. MongoDB Data API / HTTP Bridge ───────────────────────── */

// MongoDataAPIConfig configures the pure-Go MongoDB Atlas Data API / HTTP Bridge Store.
type MongoDataAPIConfig struct {
	Endpoint   string // e.g. "https://data.mongodb-api.com/app/<app-id>/endpoint/data/v1"
	APIKey     string
	DataSource string // cluster name (e.g. "Cluster0")
	Database   string
	HTTPClient *http.Client
}

// MongoDataAPIStore implements nosql.Store over MongoDB's HTTP Data API.
type MongoDataAPIStore struct {
	cfg    MongoDataAPIConfig
	client *http.Client
}

// NewMongoDataAPI creates a pure-Go MongoDB Data API nosql.Store.
func NewMongoDataAPI(cfg MongoDataAPIConfig) *MongoDataAPIStore {
	return &MongoDataAPIStore{cfg: cfg, client: httpClient(cfg.HTTPClient)}
}

func (m *MongoDataAPIStore) action(ctx context.Context, act, collection string, body map[string]any, out any) error {
	payload := map[string]any{
		"dataSource": m.cfg.DataSource,
		"database":   m.cfg.Database,
		"collection": collection,
	}
	for k, v := range body {
		payload[k] = v
	}
	raw, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(m.cfg.Endpoint, "/")+"/action/"+act, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if m.cfg.APIKey != "" {
		req.Header.Set("api-key", m.cfg.APIKey)
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return fmt.Errorf("mongodb.%s: %w", act, err)
	}
	defer resp.Body.Close()
	rb, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("mongodb.%s HTTP %d: %s", act, resp.StatusCode, strings.TrimSpace(string(rb)))
	}
	if out != nil && len(bytes.TrimSpace(rb)) > 0 {
		return json.Unmarshal(rb, out)
	}
	return nil
}

func (m *MongoDataAPIStore) Put(ctx context.Context, collection, id string, doc Document) error {
	cp := make(Document, len(doc)+1)
	for k, v := range doc {
		cp[k] = v
	}
	cp["_id"] = id
	return m.action(ctx, "replaceOne", collection, map[string]any{
		"filter":      map[string]any{"_id": id},
		"replacement": cp,
		"upsert":      true,
	}, nil)
}

func (m *MongoDataAPIStore) Get(ctx context.Context, collection, id string) (Document, error) {
	var resp struct {
		Document Document `json:"document"`
	}
	if err := m.action(ctx, "findOne", collection, map[string]any{"filter": map[string]any{"_id": id}}, &resp); err != nil {
		return nil, err
	}
	if resp.Document == nil {
		return nil, ErrNotFound
	}
	return resp.Document, nil
}

func (m *MongoDataAPIStore) Delete(ctx context.Context, collection, id string) error {
	return m.action(ctx, "deleteOne", collection, map[string]any{"filter": map[string]any{"_id": id}}, nil)
}

func (m *MongoDataAPIStore) Find(ctx context.Context, collection string, q Query) ([]Document, error) {
	body := map[string]any{}
	if len(q.Filter) > 0 {
		body["filter"] = q.Filter
	}
	if q.Limit > 0 {
		body["limit"] = q.Limit
	}
	if q.Offset > 0 {
		body["skip"] = q.Offset
	}
	if q.SortBy != "" {
		dir := 1
		if q.SortDesc {
			dir = -1
		}
		body["sort"] = map[string]int{q.SortBy: dir}
	}
	var resp struct {
		Documents []Document `json:"documents"`
	}
	if err := m.action(ctx, "find", collection, body, &resp); err != nil {
		return nil, err
	}
	return resp.Documents, nil
}

func (m *MongoDataAPIStore) Count(ctx context.Context, collection string, filter map[string]any) (int64, error) {
	docs, err := m.Find(ctx, collection, Query{Filter: filter})
	return int64(len(docs)), err
}

func (m *MongoDataAPIStore) Close() error { return nil }

/* ───────────────────────── 8. InfluxDB v2/v3 Time-Series Client ───────────────────────── */

// InfluxDBConfig configures the pure-Go InfluxDB v2/v3 HTTP Line Protocol client.
type InfluxDBConfig struct {
	Endpoint   string // e.g. "http://localhost:8086"
	Org        string
	Bucket     string
	Token      string
	HTTPClient *http.Client
}

// Point represents a single InfluxDB time-series measurement point.
type Point struct {
	Measurement string
	Tags        map[string]string
	Fields      map[string]any
	Timestamp   time.Time
}

// InfluxDBClient writes Line Protocol points and runs Flux/SQL queries over HTTP.
type InfluxDBClient struct {
	cfg    InfluxDBConfig
	client *http.Client
}

// NewInfluxDB creates a pure-Go InfluxDB time-series client.
func NewInfluxDB(cfg InfluxDBConfig) *InfluxDBClient {
	return &InfluxDBClient{cfg: cfg, client: httpClient(cfg.HTTPClient)}
}

// FormatLineProtocol formats p as valid InfluxDB Line Protocol.
func (p Point) FormatLineProtocol() string {
	var b strings.Builder
	b.WriteString(escapeLPKey(p.Measurement))
	if len(p.Tags) > 0 {
		keys := make([]string, 0, len(p.Tags))
		for k := range p.Tags {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			b.WriteByte(',')
			b.WriteString(escapeLPKey(k))
			b.WriteByte('=')
			b.WriteString(escapeLPKey(p.Tags[k]))
		}
	}
	b.WriteByte(' ')
	fkeys := make([]string, 0, len(p.Fields))
	for k := range p.Fields {
		fkeys = append(fkeys, k)
	}
	sort.Strings(fkeys)
	for i, k := range fkeys {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(escapeLPKey(k))
		b.WriteByte('=')
		b.WriteString(formatLPFieldVal(p.Fields[k]))
	}
	if !p.Timestamp.IsZero() {
		b.WriteByte(' ')
		b.WriteString(strconv.FormatInt(p.Timestamp.UnixNano(), 10))
	}
	return b.String()
}

// WritePoints sends one or more Points to InfluxDB /api/v2/write in Line Protocol.
func (c *InfluxDBClient) WritePoints(ctx context.Context, points ...Point) error {
	if len(points) == 0 {
		return nil
	}
	lines := make([]string, len(points))
	for i, p := range points {
		lines[i] = p.FormatLineProtocol()
	}
	payload := strings.Join(lines, "\n")
	u := fmt.Sprintf("%s/api/v2/write?org=%s&bucket=%s&precision=ns",
		strings.TrimRight(c.cfg.Endpoint, "/"), url.QueryEscape(c.cfg.Org), url.QueryEscape(c.cfg.Bucket))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	if c.cfg.Token != "" {
		req.Header.Set("Authorization", "Token "+c.cfg.Token)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("influxdb: write: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		rb, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("influxdb: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(rb)))
	}
	return nil
}

// QueryFlux executes a Flux query via POST /api/v2/query and returns the raw CSV response.
func (c *InfluxDBClient) QueryFlux(ctx context.Context, flux string) (string, error) {
	u := fmt.Sprintf("%s/api/v2/query?org=%s", strings.TrimRight(c.cfg.Endpoint, "/"), url.QueryEscape(c.cfg.Org))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(flux))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/vnd.flux")
	req.Header.Set("Accept", "application/csv")
	if c.cfg.Token != "" {
		req.Header.Set("Authorization", "Token "+c.cfg.Token)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("influxdb: query: %w", err)
	}
	defer resp.Body.Close()
	rb, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("influxdb: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(rb)))
	}
	return string(rb), nil
}

func escapeLPKey(s string) string {
	r := strings.NewReplacer(",", `\,`, "=", `\=`, " ", `\ `)
	return r.Replace(s)
}

func formatLPFieldVal(v any) string {
	switch x := v.(type) {
	case int:
		return strconv.Itoa(x) + "i"
	case int64:
		return strconv.FormatInt(x, 10) + "i"
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(x), 'f', -1, 32)
	case bool:
		return strconv.FormatBool(x)
	case string:
		return `"` + strings.ReplaceAll(x, `"`, `\"`) + `"`
	default:
		return `"` + strings.ReplaceAll(fmt.Sprintf("%v", v), `"`, `\"`) + `"`
	}
}

/* ───────────────────────── Pure-Go SigV4 Helper ───────────────────────── */

func signSigV4(req *http.Request, body []byte, accessKey, secretKey, sessionToken, region, service string, now time.Time) {
	amzDate := now.UTC().Format("20060102T150405Z")
	dateStamp := now.UTC().Format("20060102")
	sum := sha256.Sum256(body)
	payloadHash := hex.EncodeToString(sum[:])

	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	if sessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", sessionToken)
	}
	if req.Host == "" {
		req.Host = req.URL.Host
	}

	hdrNames := []string{"host", "x-amz-content-sha256", "x-amz-date"}
	if req.Header.Get("X-Amz-Target") != "" {
		hdrNames = append(hdrNames, "x-amz-target")
	}
	if sessionToken != "" {
		hdrNames = append(hdrNames, "x-amz-security-token")
	}
	sort.Strings(hdrNames)

	var canon strings.Builder
	for _, h := range hdrNames {
		v := strings.TrimSpace(req.Header.Get(h))
		if h == "host" {
			v = req.Host
		}
		canon.WriteString(h + ":" + v + "\n")
	}
	signedHdrs := strings.Join(hdrNames, ";")
	path := req.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	canonReq := strings.Join([]string{req.Method, path, "", canon.String(), signedHdrs, payloadHash}, "\n")
	cs := sha256.Sum256([]byte(canonReq))
	scope := fmt.Sprintf("%s/%s/%s/aws4_request", dateStamp, region, service)
	sts := strings.Join([]string{"AWS4-HMAC-SHA256", amzDate, scope, hex.EncodeToString(cs[:])}, "\n")

	hmacFn := func(k []byte, d string) []byte {
		m := hmac.New(sha256.New, k)
		_, _ = m.Write([]byte(d))
		return m.Sum(nil)
	}
	kDate := hmacFn([]byte("AWS4"+secretKey), dateStamp)
	kRegion := hmacFn(kDate, region)
	kService := hmacFn(kRegion, service)
	kSigning := hmacFn(kService, "aws4_request")
	sig := hex.EncodeToString(hmacFn(kSigning, sts))
	req.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s", accessKey, scope, signedHdrs, sig))
}
