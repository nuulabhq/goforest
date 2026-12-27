package rediscache_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/cache"
	"github.com/nuulabhq/goforest/cache/rediscache"
	"github.com/redis/go-redis/v9"
	"github.com/redis/rueidis"
)

func options(t testing.TB) *redis.Options {
	t.Helper()
	url := os.Getenv("FOREST_TEST_REDIS_URL")
	if url == "" {
		t.Skip("set FOREST_TEST_REDIS_URL to test Redis")
	}
	opt, err := redis.ParseURL(url)
	if err != nil {
		t.Fatal(err)
	}
	return opt
}

func open(t testing.TB, addr, prefix string) *rediscache.Store {
	t.Helper()
	opt := options(t)
	if addr == "" {
		addr = opt.Addr
	}
	s, err := rediscache.New(rediscache.Config{Address: addr, Username: opt.Username, Password: opt.Password, DB: opt.DB, TLSConfig: opt.TLSConfig, Prefix: prefix})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func testPrefix() string { return fmt.Sprintf("foresttest:%d:", time.Now().UnixNano()) }

func want(t testing.TB, s cache.Store, key, value string, hit bool) {
	t.Helper()
	b, ok, err := s.Get(context.Background(), key)
	if err != nil || ok != hit || string(b) != value {
		t.Fatalf("GET %q = %q, hit=%t, err=%v; want %q, hit=%t", key, b, ok, err, value, hit)
	}
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestUnreachableRedis(t *testing.T) {
	if s, err := rediscache.New(rediscache.Config{Address: "127.0.0.1:1"}); err == nil {
		s.Close()
		t.Fatal("connected to a closed port")
	}
}

func TestStore(t *testing.T) {
	ctx, prefix := t.Context(), testPrefix()
	s := open(t, "", prefix)
	other := open(t, "", prefix+"x:")
	native := redis.NewClient(options(t))
	defer native.Close()
	peer := cache.NewRedis(cache.RedisConfig{Client: native, Prefix: prefix})
	defer peer.Clear(context.Background())

	want(t, s, "k", "", false)
	must(t, s.Set(ctx, "k", []byte("a\x00\r\nb"), 0))
	want(t, s, "k", "a\x00\r\nb", true)
	want(t, peer, "k", "a\x00\r\nb", true)
	want(t, other, "k", "", false)
	if ttl := native.PTTL(ctx, prefix+"k").Val(); ttl < 4*time.Minute || ttl > 5*time.Minute {
		t.Fatalf("default TTL = %v", ttl)
	}
	must(t, s.Set(ctx, "empty", nil, time.Minute))
	want(t, s, "empty", "", true)

	// A write from another client is visible at once, so nothing is cached here.
	must(t, peer.Set(ctx, "k", []byte("new"), time.Minute))
	want(t, s, "k", "new", true)
	b, _, _ := s.Get(ctx, "k")
	b[0] = 'X'
	want(t, s, "k", "new", true)

	must(t, s.Set(ctx, "short", []byte("v"), 40*time.Millisecond))
	must(t, s.Set(ctx, "tiny", []byte("v"), time.Nanosecond))
	time.Sleep(80 * time.Millisecond)
	want(t, s, "short", "", false)
	want(t, s, "tiny", "", false)

	a, bb := cache.WithNamespace(s, "a"), cache.WithNamespace(s, "b")
	must(t, a.Set(ctx, "k", []byte("A"), time.Minute))
	want(t, bb, "k", "", false)
	want(t, a, "k", "A", true)

	// Tags work across both implementations.
	must(t, s.SetWithTags(ctx, "t1", []byte("1"), 1500*time.Millisecond, "g", "h"))
	if ttl := native.PTTL(ctx, prefix+"tag:g").Val(); ttl < 1500*time.Millisecond {
		t.Fatalf("tag TTL = %v, shorter than its entry", ttl)
	}
	must(t, peer.SetWithTags(ctx, "t2", []byte("2"), time.Minute, "g"))
	must(t, s.InvalidateTag(ctx, "g"))
	want(t, s, "t1", "", false)
	want(t, s, "t2", "", false)
	must(t, s.SetWithTags(ctx, "t3", []byte("3"), time.Minute, "g"))
	must(t, peer.InvalidateTag(ctx, "g"))
	want(t, s, "t3", "", false)
	must(t, s.InvalidateTag(ctx, "absent"))

	must(t, s.Delete(ctx, "k"))
	want(t, s, "k", "", false)
	outside := prefix[:len(prefix)-1] + "-outside"
	must(t, native.Set(ctx, outside, "keep", time.Minute).Err())
	defer native.Del(context.Background(), outside)
	for i := range 450 {
		must(t, s.Set(ctx, strconv.Itoa(i), []byte("v"), time.Minute))
	}
	must(t, s.Clear(ctx))
	want(t, s, "0", "", false)
	want(t, s, "449", "", false)
	if native.Get(ctx, outside).Val() != "keep" {
		t.Fatal("Clear removed a key outside the prefix")
	}
}

func TestCallerOwnsClient(t *testing.T) {
	opt := options(t)
	client, err := rueidis.NewClient(rueidis.ClientOption{InitAddress: []string{opt.Addr}, Username: opt.Username, Password: opt.Password, SelectDB: opt.DB, TLSConfig: opt.TLSConfig, ForceSingleClient: true})
	must(t, err)
	defer client.Close()
	s, err := rediscache.New(rediscache.Config{Client: client})
	must(t, err)
	must(t, s.Close())
	must(t, client.Do(t.Context(), client.B().Ping().Build()).Error())

	owned := open(t, "", testPrefix())
	must(t, owned.Close())
	if _, _, err := owned.Get(t.Context(), "k"); err == nil {
		t.Fatal("owned client still open")
	}
}

// proxy forwards to Redis, counts GETs and can hold back or drop traffic.
type proxy struct {
	net.Listener
	gets atomic.Int64
	hold sync.RWMutex // locked to hold replies back
	mu   sync.Mutex
	open []net.Conn
}

func newProxy(t *testing.T, target string) *proxy {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	p := &proxy{Listener: l}
	t.Cleanup(func() { l.Close(); p.drop() })
	go func() {
		for {
			in, err := l.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", target)
			if err != nil {
				in.Close()
				continue
			}
			p.mu.Lock()
			p.open = append(p.open, in, out)
			p.mu.Unlock()
			go func() {
				defer out.Close()
				var tail []byte
				buf := make([]byte, 32<<10)
				token := []byte("$3\r\nGET\r\n")
				for {
					n, err := in.Read(buf)
					data := append(tail, buf[:n]...)
					p.gets.Add(int64(bytes.Count(data, token)))
					tail = bytes.Clone(data[max(0, len(data)-len(token)+1):])
					if _, werr := out.Write(buf[:n]); err != nil || werr != nil {
						return
					}
				}
			}()
			go func() {
				defer in.Close()
				buf := make([]byte, 32<<10)
				for {
					n, err := out.Read(buf)
					p.hold.RLock()
					_, werr := in.Write(buf[:n])
					p.hold.RUnlock()
					if err != nil || werr != nil {
						return
					}
				}
			}()
		}
	}()
	return p
}

func (p *proxy) drop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.open {
		c.Close()
	}
	p.open = nil
}

func TestConcurrentReadsEachReachRedis(t *testing.T) {
	p := newProxy(t, options(t).Addr)
	s := open(t, p.Addr().String(), testPrefix())
	defer s.Clear(context.Background())
	for i := range 16 {
		must(t, s.Set(t.Context(), strconv.Itoa(i), []byte(strconv.Itoa(i)), time.Minute))
	}
	var wg sync.WaitGroup
	for g := range 64 {
		wg.Go(func() {
			for i := range 100 {
				key := strconv.Itoa((g + i) % 16)
				b, ok, err := s.Get(t.Context(), key)
				if err != nil || !ok || string(b) != key {
					t.Errorf("GET %q = %q, hit=%t, err=%v", key, b, ok, err)
				}
			}
		})
	}
	wg.Wait()
	if n := p.gets.Load(); n != 6400 {
		t.Fatalf("Redis received %d GETs, want 6400", n)
	}
}

func TestCancelAndReconnect(t *testing.T) {
	p := newProxy(t, options(t).Addr)
	s := open(t, p.Addr().String(), testPrefix())
	defer s.Clear(context.Background())
	for i := range 32 {
		must(t, s.Set(t.Context(), strconv.Itoa(i), []byte(strconv.Itoa(i)), time.Minute))
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := s.Get(canceled, "1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled context: %v", err)
	}
	if n := p.gets.Load(); n != 0 {
		t.Fatalf("canceled read sent %d GETs", n)
	}

	// Callers leave while replies are held back; later readers sharing the
	// connections must still get their own values.
	p.hold.Lock()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	start := time.Now()
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			if _, _, err := s.Get(ctx, strconv.Itoa(i)); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("held read: %v", err)
			}
		})
	}
	wg.Wait()
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("cancellation took %v", d)
	}
	for i := 16; i < 32; i++ {
		wg.Go(func() {
			key := strconv.Itoa(i)
			if b, ok, err := s.Get(t.Context(), key); err != nil || !ok || string(b) != key {
				t.Errorf("GET %q = %q, hit=%t, err=%v", key, b, ok, err)
			}
		})
	}
	time.Sleep(20 * time.Millisecond)
	p.hold.Unlock()
	wg.Wait()

	// A lost connection fails its reads without resending them.
	p.hold.Lock()
	before := p.gets.Load()
	errc := make(chan error, 1)
	go func() { _, _, err := s.Get(t.Context(), "1"); errc <- err }()
	for p.gets.Load() == before {
		time.Sleep(time.Millisecond)
	}
	p.drop()
	p.hold.Unlock()
	if err := <-errc; err == nil {
		t.Fatal("read survived a lost connection")
	}
	if n := p.gets.Load() - before; n != 1 {
		t.Fatalf("lost read was sent %d times", n)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if b, ok, err := s.Get(t.Context(), "1"); err == nil && ok && string(b) == "1" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("did not reconnect")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func BenchmarkParallelGet(b *testing.B) {
	client := redis.NewClient(options(b))
	defer client.Close()
	prefix := testPrefix()
	direct := cache.NewRedis(cache.RedisConfig{Client: client, Prefix: prefix})
	piped, err := cache.NewPipelinedRedis(cache.RedisConfig{Client: client, Prefix: prefix})
	must(b, err)
	must(b, direct.Set(b.Context(), "k", []byte("product-1"), time.Hour))
	defer direct.Clear(context.Background())
	for _, c := range []struct {
		name  string
		store cache.Store
	}{{"direct", direct}, {"autopipeline", piped}, {"rediscache", open(b, "", prefix)}} {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetParallelism(8)
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					if _, ok, err := c.store.Get(b.Context(), "k"); err != nil || !ok {
						b.Error(ok, err)
						return
					}
				}
			})
		})
	}
}

func TestRedisIsolation(t *testing.T) {
	ctx := t.Context()
	prefix := testPrefix()
	cli := redis.NewClient(options(t))
	defer cli.Close()
	a := cache.NewRedis(cache.RedisConfig{Client: cli, Prefix: prefix})
	b := open(t, "", prefix)
	defer a.Clear(context.Background())
	type tagged interface {
		cache.Store
		cache.Tagger
	}
	for _, s := range []tagged{a, b} {
		// Both drivers must keep a tag valid for its longest-lived member.
		must(t, s.SetWithTags(ctx, "long", []byte("long"), time.Minute, "list"))
		must(t, s.SetWithTags(ctx, "short", []byte("short"), time.Second, "list"))
		if ttl := cli.PTTL(ctx, prefix+"tag:list").Val(); ttl < 55*time.Second {
			t.Fatalf("shared tag cut short: %v", ttl)
		}
		outside := prefix[:len(prefix)-1] + "-neighbor"
		must(t, cli.Set(ctx, outside, "keep", time.Minute).Err())
		defer cli.Del(context.Background(), outside)
		must(t, cli.SAdd(ctx, prefix+"tag:list", outside).Err())
		must(t, s.InvalidateTag(ctx, "list"))
		want(t, s, "long", "", false)
		if cli.Get(ctx, outside).Val() != "keep" {
			t.Fatal("tag crossed store prefix")
		}

		for _, name := range []string{"tenant*", "tenant?", "tenant[1]", `tenant\*`} {
			ns := cache.WithNamespace(s, name)
			must(t, ns.Set(ctx, "k", []byte("gone"), time.Minute))
			must(t, s.Set(ctx, "tenant1:k", []byte("keep"), time.Minute))
			must(t, ns.Clear(ctx))
			want(t, ns, "k", "", false)
			want(t, s, "tenant1:k", "keep", true)
		}
	}
	tier := cache.NewTiered(cache.NewMemory(), b)
	must(t, tier.Set(ctx, "a:k", []byte("A"), time.Minute))
	must(t, tier.Set(ctx, "b:k", []byte("B"), time.Minute))
	must(t, cache.WithNamespace(tier, "a").Clear(ctx))
	for _, s := range []cache.Store{tier, b} {
		want(t, s, "a:k", "", false)
		want(t, s, "b:k", "B", true)
	}
}

func TestPreCanceledAndProtocolErrors(t *testing.T) {
	ctx := t.Context()
	prefix := testPrefix()
	cli := redis.NewClient(options(t))
	defer cli.Close()
	s := open(t, "", prefix)
	defer s.Clear(context.Background())

	canceled, cancel := context.WithCancel(ctx)
	cancel()

	if _, hit, err := s.GetString(canceled, "k"); !errors.Is(err, context.Canceled) || hit {
		t.Fatalf("GetString(canceled) = hit=%t err=%v", hit, err)
	}
	if err := s.Set(canceled, "k", []byte("v"), time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("Set(canceled) = %v", err)
	}
	if err := s.SetWithTags(canceled, "k", []byte("v"), time.Minute, "tag1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("SetWithTags(canceled) = %v", err)
	}
	if err := s.InvalidateTag(canceled, "tag1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("InvalidateTag(canceled) = %v", err)
	}
	if err := s.Delete(canceled, "k"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Delete(canceled) = %v", err)
	}
	if err := s.ClearPrefix(canceled, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("ClearPrefix(canceled) = %v", err)
	}
	// None of the canceled writes should have reached Redis.
	want(t, s, "k", "", false)

	// A Redis protocol-level error (WRONGTYPE) must not poison the connection.
	must(t, cli.SAdd(ctx, prefix+"setkey", "member").Err())
	if _, hit, err := s.GetString(ctx, "setkey"); err == nil || hit {
		t.Fatalf("GetString(setkey) = hit=%t err=%v; want error", hit, err)
	}
	// Subsequent operations on the same store continue to work, including large payloads.
	large := bytes.Repeat([]byte("a\x00\r\nb"), 20000) // 100 KB > 64 KB buffer
	must(t, s.Set(ctx, "large", large, time.Minute))
	gotStr, hit, err := s.GetString(ctx, "large")
	if err != nil || !hit || !bytes.Equal([]byte(gotStr), large) {
		t.Fatalf("GetString(large) hit=%t len=%d err=%v", hit, len(gotStr), err)
	}
	gotBytes, hit, err := s.Get(ctx, "large")
	if err != nil || !hit || !bytes.Equal(gotBytes, large) {
		t.Fatalf("Get(large) hit=%t len=%d err=%v", hit, len(gotBytes), err)
	}
}

func TestRedisBatchedReads(t *testing.T) {
	p := newProxy(t, options(t).Addr)
	prefix := testPrefix()
	s := open(t, p.Addr().String(), prefix)
	defer s.Clear(context.Background())
	ctx := t.Context()
	must(t, s.Set(ctx, "empty", []byte{}, time.Minute))
	must(t, s.Set(ctx, "fruit", []byte("pear"), time.Minute))
	if got, err := s.GetStrings(ctx); err != nil || len(got) != 0 {
		t.Fatalf("empty read: %v %v", got, err)
	}
	var keys []string
	for range 93 {
		keys = append(keys, "empty", "missing", "fruit")
	}
	got, err := s.GetStrings(ctx, keys...)
	must(t, err)
	expected := []rediscache.StringResult{{Found: true}, {}, {Value: "pear", Found: true}}
	if len(got) != len(keys) {
		t.Fatal("short result")
	}
	for i, v := range got {
		if v != expected[i%3] {
			t.Fatalf("result %d: %+v", i, v)
		}
	}
	if n := p.gets.Load(); n != int64(len(keys)) {
		t.Fatalf("sent %d GETs for %d keys", n, len(keys))
	}
	c, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = s.GetStrings(c, "fruit"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	native := redis.NewClient(options(t))
	defer native.Close()
	must(t, native.LPush(ctx, prefix+"list", "v").Err())
	if partial, e := s.GetStrings(ctx, "fruit", "list"); e == nil || partial != nil {
		t.Fatalf("expected whole read to fail, got %v, %v", partial, e)
	}
}

func TestRedisReadAdmission(t *testing.T) {
	opt := options(t)
	if _, err := rediscache.New(rediscache.Config{MaxActiveReads: -1}); err == nil {
		t.Fatal("negative limit accepted")
	}
	p := newProxy(t, opt.Addr)
	// Use a single socket so a lazy connection handshake cannot end up
	// behind the proxy's reply barrier.
	client, err := rueidis.NewClient(rueidis.ClientOption{
		InitAddress: []string{p.Addr().String()}, Username: opt.Username, Password: opt.Password,
		SelectDB: opt.DB, ForceSingleClient: true, PipelineMultiplex: -1, DisableCache: true,
	})
	must(t, err)
	defer client.Close()
	s, err := rediscache.New(rediscache.Config{Client: client, Prefix: testPrefix(), MaxActiveReads: 1})
	must(t, err)
	defer s.Close()
	// Open the connection for this key before stalling the next response.
	must(t, s.Set(t.Context(), "x", []byte("first"), time.Minute))
	defer s.Clear(context.Background())
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	release := sync.OnceFunc(p.hold.Unlock)
	p.hold.Lock()
	defer release()
	done := make(chan error, 1)
	go func() { _, _, e := s.GetString(ctx, "x"); done <- e }()
	for p.gets.Load() == 0 {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
	if _, _, e := s.Get(ctx, "x"); !errors.Is(e, rediscache.ErrReadBusy) {
		t.Fatalf("excess read: %v", e)
	}
	if _, e := s.GetStrings(ctx, "x", "y"); !errors.Is(e, rediscache.ErrReadBusy) {
		t.Fatalf("excess batch: %v", e)
	}
	cancel()
	if e := <-done; !errors.Is(e, context.Canceled) {
		t.Fatalf("caller cancellation: %v", e)
	}
	if _, _, e := s.Get(t.Context(), "x"); !errors.Is(e, rediscache.ErrReadBusy) {
		t.Fatalf("permit released before reply: %v", e)
	}
	release()
	limit := time.Now().Add(2 * time.Second)
	for {
		v, ok, e := s.GetString(t.Context(), "x")
		if errors.Is(e, rediscache.ErrReadBusy) && time.Now().Before(limit) {
			time.Sleep(time.Millisecond)
			continue
		}
		if !ok || e != nil || v != "first" {
			t.Fatalf("permit recovery: %q %v %v", v, ok, e)
		}
		break
	}
	if n := p.gets.Load(); n != 2 {
		t.Fatalf("overload reached Redis: %d GETs", n)
	}
}
