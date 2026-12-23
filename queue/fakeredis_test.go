package queue

import (
	"bufio"
	"fmt"
	"io"
	"math"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

// fakeRedis is a tiny in-process RESP2 server implementing the commands the
// queue package uses. It exists so Redis-backed code can be tested without a
// real server.
type fakeRedis struct {
	ln    net.Listener
	mu    sync.Mutex
	lists map[string][]string // index 0 = head (LPUSH side)
	zsets map[string]map[string]float64
	kv    map[string]string
}

func startFakeRedis(t *testing.T) *fakeRedis {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeRedis{ln: ln, lists: map[string][]string{}, zsets: map[string]map[string]float64{}, kv: map[string]string{}}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return f
}

func (f *fakeRedis) Addr() string { return f.ln.Addr().String() }

func (f *fakeRedis) client() *redis.Client {
	return redis.NewClient(&redis.Options{Addr: f.Addr(), DisableIdentity: true})
}

func (f *fakeRedis) serve(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	w := bufio.NewWriter(c)
	for {
		args, err := readCommand(r)
		if err != nil {
			return
		}
		f.exec(w, args)
		if w.Flush() != nil {
			return
		}
	}
}

func readCommand(r *bufio.Reader) ([]string, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	line = strings.TrimRight(line, "\r\n")
	if !strings.HasPrefix(line, "*") {
		return strings.Fields(line), nil
	}
	n, _ := strconv.Atoi(line[1:])
	args := make([]string, n)
	for i := 0; i < n; i++ {
		hdr, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		l, _ := strconv.Atoi(strings.TrimRight(hdr, "\r\n")[1:])
		buf := make([]byte, l+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		args[i] = string(buf[:l])
	}
	return args, nil
}

func wSimple(w *bufio.Writer, s string) { fmt.Fprintf(w, "+%s\r\n", s) }
func wErr(w *bufio.Writer, s string)    { fmt.Fprintf(w, "-%s\r\n", s) }
func wInt(w *bufio.Writer, n int64)     { fmt.Fprintf(w, ":%d\r\n", n) }
func wNil(w *bufio.Writer)              { w.WriteString("$-1\r\n") }
func wNilArr(w *bufio.Writer)           { w.WriteString("*-1\r\n") }
func wBulk(w *bufio.Writer, s string)   { fmt.Fprintf(w, "$%d\r\n%s\r\n", len(s), s) }
func wArr(w *bufio.Writer, items []string) {
	fmt.Fprintf(w, "*%d\r\n", len(items))
	for _, it := range items {
		wBulk(w, it)
	}
}

func fmtScore(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

func parseBound(s string) (float64, bool) {
	excl := strings.HasPrefix(s, "(")
	s = strings.TrimPrefix(s, "(")
	switch s {
	case "-inf":
		return math.Inf(-1), excl
	case "+inf", "inf":
		return math.Inf(1), excl
	}
	v, _ := strconv.ParseFloat(s, 64)
	return v, excl
}

type zm struct {
	m string
	s float64
}

func (f *fakeRedis) sorted(key string) []zm {
	z := f.zsets[key]
	out := make([]zm, 0, len(z))
	for m, s := range z {
		out = append(out, zm{m, s})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].s != out[j].s {
			return out[i].s < out[j].s
		}
		return out[i].m < out[j].m
	})
	return out
}

func (f *fakeRedis) exec(w *bufio.Writer, args []string) {
	if len(args) == 0 {
		wErr(w, "ERR empty command")
		return
	}
	cmd := strings.ToUpper(args[0])
	if cmd == "BRPOP" {
		timeout, _ := strconv.ParseFloat(args[len(args)-1], 64)
		deadline := time.Now().Add(time.Duration(timeout * float64(time.Second)))
		for {
			f.mu.Lock()
			for _, key := range args[1 : len(args)-1] {
				l := f.lists[key]
				if len(l) > 0 {
					v := l[len(l)-1]
					f.lists[key] = l[:len(l)-1]
					f.mu.Unlock()
					wArr(w, []string{key, v})
					return
				}
			}
			f.mu.Unlock()
			if timeout > 0 && time.Now().After(deadline) {
				wNilArr(w)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	switch cmd {
	case "PING":
		wSimple(w, "PONG")
	case "SELECT", "QUIT":
		wSimple(w, "OK")
	case "LPUSH":
		key := args[1]
		for _, v := range args[2:] {
			f.lists[key] = append([]string{v}, f.lists[key]...)
		}
		wInt(w, int64(len(f.lists[key])))
	case "RPOP":
		l := f.lists[args[1]]
		if len(l) == 0 {
			wNil(w)
			return
		}
		v := l[len(l)-1]
		f.lists[args[1]] = l[:len(l)-1]
		wBulk(w, v)
	case "LLEN":
		wInt(w, int64(len(f.lists[args[1]])))
	case "LINDEX":
		l := f.lists[args[1]]
		i, _ := strconv.Atoi(args[2])
		if i < 0 {
			i += len(l)
		}
		if i < 0 || i >= len(l) {
			wNil(w)
			return
		}
		wBulk(w, l[i])
	case "LRANGE":
		l := f.lists[args[1]]
		start, _ := strconv.Atoi(args[2])
		stop, _ := strconv.Atoi(args[3])
		if start < 0 {
			start += len(l)
		}
		if stop < 0 {
			stop += len(l)
		}
		if start < 0 {
			start = 0
		}
		if stop >= len(l) {
			stop = len(l) - 1
		}
		if start > stop {
			wArr(w, nil)
			return
		}
		wArr(w, l[start:stop+1])
	case "LTRIM":
		l := f.lists[args[1]]
		start, _ := strconv.Atoi(args[2])
		stop, _ := strconv.Atoi(args[3])
		if stop < 0 {
			stop += len(l)
		}
		if stop >= len(l) {
			stop = len(l) - 1
		}
		if start <= stop && start < len(l) {
			f.lists[args[1]] = append([]string(nil), l[start:stop+1]...)
		} else {
			f.lists[args[1]] = nil
		}
		wSimple(w, "OK")
	case "LREM":
		l := f.lists[args[1]]
		n, _ := strconv.Atoi(args[2])
		out := l[:0:0]
		removed := 0
		for _, v := range l {
			if v == args[3] && (n == 0 || removed < n) {
				removed++
				continue
			}
			out = append(out, v)
		}
		f.lists[args[1]] = out
		wInt(w, int64(removed))
	case "ZADD":
		key := args[1]
		if f.zsets[key] == nil {
			f.zsets[key] = map[string]float64{}
		}
		added := 0
		for i := 2; i+1 < len(args); i += 2 {
			s, _ := strconv.ParseFloat(args[i], 64)
			if _, ok := f.zsets[key][args[i+1]]; !ok {
				added++
			}
			f.zsets[key][args[i+1]] = s
		}
		wInt(w, int64(added))
	case "ZREM":
		removed := 0
		for _, m := range args[2:] {
			if _, ok := f.zsets[args[1]][m]; ok {
				delete(f.zsets[args[1]], m)
				removed++
			}
		}
		wInt(w, int64(removed))
	case "ZCARD":
		wInt(w, int64(len(f.zsets[args[1]])))
	case "ZPOPMAX":
		s := f.sorted(args[1])
		if len(s) == 0 {
			wArr(w, nil)
			return
		}
		top := s[len(s)-1]
		delete(f.zsets[args[1]], top.m)
		wArr(w, []string{top.m, fmtScore(top.s)})
	case "ZRANGE":
		s := f.sorted(args[1])
		start, _ := strconv.Atoi(args[2])
		stop, _ := strconv.Atoi(args[3])
		if stop < 0 || stop >= len(s) {
			stop = len(s) - 1
		}
		var out []string
		for i := start; i <= stop; i++ {
			out = append(out, s[i].m)
		}
		wArr(w, out)
	case "ZREVRANGE":
		s := f.sorted(args[1])
		start, _ := strconv.Atoi(args[2])
		stop, _ := strconv.Atoi(args[3])
		var out []string
		for i := len(s) - 1 - start; i >= 0 && i >= len(s)-1-stop; i-- {
			out = append(out, s[i].m)
		}
		wArr(w, out)
	case "ZRANGEBYSCORE":
		min, minEx := parseBound(args[2])
		max, maxEx := parseBound(args[3])
		withScores := false
		offset, count := 0, -1
		for i := 4; i < len(args); i++ {
			switch strings.ToUpper(args[i]) {
			case "WITHSCORES":
				withScores = true
			case "LIMIT":
				offset, _ = strconv.Atoi(args[i+1])
				count, _ = strconv.Atoi(args[i+2])
				i += 2
			}
		}
		var out []string
		idx := 0
		for _, e := range f.sorted(args[1]) {
			if e.s < min || (minEx && e.s == min) || e.s > max || (maxEx && e.s == max) {
				continue
			}
			if idx < offset {
				idx++
				continue
			}
			if count >= 0 && len(out) >= count*(map[bool]int{true: 2, false: 1}[withScores]) {
				break
			}
			out = append(out, e.m)
			if withScores {
				out = append(out, fmtScore(e.s))
			}
		}
		wArr(w, out)
	case "INCR":
		n, _ := strconv.ParseInt(f.kv[args[1]], 10, 64)
		n++
		f.kv[args[1]] = strconv.FormatInt(n, 10)
		wInt(w, n)
	case "EXPIRE":
		wInt(w, 1)
	case "GET":
		v, ok := f.kv[args[1]]
		if !ok {
			wNil(w)
			return
		}
		wBulk(w, v)
	case "SET":
		f.kv[args[1]] = args[2]
		wSimple(w, "OK")
	case "DEL":
		n := 0
		for _, k := range args[1:] {
			if _, ok := f.kv[k]; ok {
				n++
			}
			delete(f.kv, k)
			delete(f.lists, k)
			delete(f.zsets, k)
		}
		wInt(w, int64(n))
	default:
		wErr(w, "ERR unknown command '"+args[0]+"'")
	}
}

// listLen / zLen read state directly for assertions.
func (f *fakeRedis) listLen(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.lists[key])
}

func (f *fakeRedis) zLen(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.zsets[key])
}
