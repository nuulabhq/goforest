package fastengine

import (
	"bufio"
	"bytes"
	"io"
	"net/http"
	"testing"
	"time"
)

// A buffered response is all-or-nothing. Splitting the same payload across
// ForestWrite and Write must preserve the outcome, including when the first
// write sealed the response and a second write exceeds the limit.
func FuzzResponsePartitions(f *testing.F) {
	sample := []byte("Pine\x00🌲")
	for split := 0; split <= len(sample); split++ {
		f.Add(sample, uint16(split))
	}
	f.Add([]byte{}, uint16(0))

	f.Fuzz(func(t *testing.T, payload []byte, split uint16) {
		if len(payload) > 8<<10 {
			t.Skip()
		}
		n := int(split) % (len(payload) + 1)
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			checkResponsePartition(t, payload, n, max(1, len(payload)), method)
			if len(payload) > 1 {
				checkResponsePartition(t, payload, n, len(payload)-1, method)
			}
		}
	})
}

func TestResponsePartitionAtFlushSize(t *testing.T) {
	// Keep large seeds out of the fuzzer's mutation loop.
	payload := bytes.Repeat([]byte("x"), flushSize+1)
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		checkResponsePartition(t, payload[:flushSize], flushSize-1, flushSize, method)
		checkResponsePartition(t, payload, flushSize, flushSize, method)
	}
}

func checkResponsePartition(t *testing.T, payload []byte, n, limit int, method string) {
	t.Helper()
	s := &server{config: Engine{MaxResponseBodySize: limit}}
	s.setDate(time.Unix(0, 0))
	o := outputs.Get().(*output)
	defer o.recycle()
	o.server = s
	o.reset()
	w := &response{o}

	// A write failure may replace only this reply, never the pending one.
	w.Header().Set("X-Prior", "one")
	w.WriteHeader(http.StatusNoContent)
	w.complete()
	prior := bytes.Clone(o.out)
	o.reset()
	o.head = method == http.MethodHead

	if !w.ForestHeader("X-Current", "two", false) {
		t.Fatal("direct header rejected")
	}
	// The caller owns both slices and can reuse each immediately.
	b := bytes.Clone(payload)
	ok, err := w.ForestWrite(http.StatusCreated, "application/octet-stream", b[:n])
	clear(b[:n])
	if !ok {
		t.Fatal("direct response rejected")
	}
	if err == nil && n < len(b) {
		_, err = w.Write(b[n:])
		clear(b[n:])
	}
	overflow := len(payload) > limit
	if (overflow && err != ErrResponseTooLarge) || (!overflow && err != nil) {
		t.Fatalf("%s split=%d limit=%d: write error %v", method, n, limit, err)
	}
	w.complete()
	if !bytes.HasPrefix(o.out, prior) {
		t.Fatal("pending reply changed")
	}

	// The reference depends only on the complete representation and method.
	status, tag, want := http.StatusCreated, "two", payload
	if overflow {
		status, tag, want = http.StatusInternalServerError, "", []byte("Internal Server Error")
	}
	reader := bufio.NewReader(bytes.NewReader(o.out[len(prior):]))
	resp, err := http.ReadResponse(reader, &http.Request{Method: method})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != status || resp.Close != overflow || resp.Header.Get("X-Current") != tag || resp.Header.Get("X-Prior") != "" {
		t.Fatalf("%s split=%d limit=%d: got status=%d close=%t headers=%v, want status=%d close=%t tag=%q",
			method, n, limit, resp.StatusCode, resp.Close, resp.Header, status, overflow, tag)
	}
	if (len(want) > 0 || method != http.MethodHead) && resp.ContentLength != int64(len(want)) {
		t.Fatalf("%s: Content-Length %d, want %d", method, resp.ContentLength, len(want))
	}
	if method == http.MethodHead {
		want = nil
	}
	if _, err := reader.Peek(1); err != io.EOF || !bytes.Equal(body, want) {
		t.Fatalf("%s split=%d limit=%d: body differs or extra bytes after response", method, n, limit)
	}
}
