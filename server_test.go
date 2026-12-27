package forest_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/fastengine"
)

func generateTestTLS(t *testing.T) (tlsCert tls.Certificate, certPool *x509.CertPool, certFile, keyFile string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	dir := t.TempDir()
	certFile = filepath.Join(dir, "cert.pem")
	keyFile = filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	tlsCert, err = tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	certPool = x509.NewCertPool()
	if !certPool.AppendCertsFromPEM(certPEM) {
		t.Fatal("failed to append test cert")
	}
	return tlsCert, certPool, certFile, keyFile
}

func shortTempDir(t *testing.T) string {
	t.Helper()
	// macOS limits Unix socket paths to ~104 bytes; use a short temp directory.
	dir, err := os.MkdirTemp("", "fg-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func discardLogger() *slog.Logger {
	return slog.New(slog.DiscardHandler)
}

func TestServeListenerLifecycleAndHooksOnce(t *testing.T) {
	var (
		mu       sync.Mutex
		events   []string
		initCnt  atomic.Int32
		bootCnt  atomic.Int32
		shutCnt  atomic.Int32
		destCnt  atomic.Int32
		appShCnt atomic.Int32
	)
	record := func(name string, cnt *atomic.Int32) func(context.Context, *forest.Container) error {
		return func(context.Context, *forest.Container) error {
			cnt.Add(1)
			mu.Lock()
			events = append(events, name)
			mu.Unlock()
			return nil
		}
	}
	mod := forest.NewModule("srv").
		OnInit(record("init", &initCnt)).
		OnBootstrap(record("bootstrap", &bootCnt)).
		OnShutdown(record("before_shutdown", &shutCnt)).
		OnDestroy(record("destroy", &destCnt)).
		OnAppShutdown(func(_ context.Context, _ *forest.Container, _ string) error {
			appShCnt.Add(1)
			mu.Lock()
			events = append(events, "app_shutdown")
			mu.Unlock()
			return nil
		})

	app := forest.New([]*forest.Module{mod}, forest.WithLogger(discardLogger()))
	if err := app.ServeListener(t.Context(), nil); err == nil {
		t.Fatal("expected error for nil listener")
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	app.Router().GET("/slow", func(c *forest.Ctx) error {
		close(entered)
		<-release
		return c.Text(200, "drained")
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- app.ServeListener(ctx, ln) }()

	reqDone := make(chan string, 1)
	go func() {
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Get("http://" + addr + "/slow")
		if err != nil {
			reqDone <- "ERR:" + err.Error()
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		reqDone <- string(b)
	}()

	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("request did not reach handler")
	}

	cancel()
	// Give shutdown time to reach drain phase; destroy must NOT run yet.
	time.Sleep(30 * time.Millisecond)
	if destCnt.Load() != 0 {
		t.Fatal("OnModuleDestroy ran before in-flight request drained")
	}
	close(release)

	if got := <-reqDone; got != "drained" {
		t.Fatalf("in-flight request got %q, want drained", got)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ServeListener returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ServeListener did not return")
	}
	if err := app.Close(nil); err != nil {
		t.Fatalf("second Close returned %v", err)
	}
	if err := ln.Close(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("supplied listener not closed: %v", err)
	}
	if initCnt.Load() != 1 || bootCnt.Load() != 1 || shutCnt.Load() != 1 || destCnt.Load() != 1 || appShCnt.Load() != 1 {
		t.Fatalf("hook counts: init=%d boot=%d shut=%d dest=%d appShut=%d",
			initCnt.Load(), bootCnt.Load(), shutCnt.Load(), destCnt.Load(), appShCnt.Load())
	}
	wantOrder := []string{"init", "bootstrap", "before_shutdown", "destroy", "app_shutdown"}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(events, wantOrder) {
		t.Fatalf("events = %v, want %v", events, wantOrder)
	}
}

func TestStartupCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	t.Run("pre-canceled ListenContext", func(t *testing.T) {
		app := forest.New(nil, forest.WithLogger(discardLogger()))
		err := app.ListenContext(ctx, "127.0.0.1:0")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v, want context.Canceled", err)
		}
		if app.IsShuttingDown() {
			t.Fatal("pre-bind cancellation should not close app")
		}
	})

	t.Run("pre-canceled ServeListener", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		app := forest.New(nil, forest.WithLogger(discardLogger()))
		err = app.ServeListener(ctx, ln)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v, want context.Canceled", err)
		}
	})

	t.Run("canceled during bootstrap hook", func(t *testing.T) {
		bCtx, bCancel := context.WithCancel(t.Context())
		mod := forest.NewModule("boot").OnBootstrap(func(c context.Context, _ *forest.Container) error {
			bCancel()
			return c.Err()
		})
		app := forest.New([]*forest.Module{mod}, forest.WithLogger(discardLogger()))
		err := app.ListenContext(bCtx, "127.0.0.1:0")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v, want context.Canceled", err)
		}
	})
}

func TestTLSAndHTTP2Negotiation(t *testing.T) {
	tlsCert, pool, certFile, keyFile := generateTestTLS(t)

	t.Run("TLS negotiates HTTP/2 by default", func(t *testing.T) {
		app := forest.New(nil, forest.WithLogger(discardLogger()))
		app.Router().GET("/proto", func(c *forest.Ctx) error {
			return c.Text(200, c.Request().Proto)
		})
		h, err := app.Start(t.Context(), forest.ListenerConfig{
			Addr:      "127.0.0.1:0",
			TLSConfig: &tls.Config{Certificates: []tls.Certificate{tlsCert}},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = h.Shutdown(t.Context())
			_ = h.Wait()
		}()

		infos := h.Listeners()
		if len(infos) != 1 || !infos[0].TLS || infos[0].H2C {
			t.Fatalf("unexpected listener info: %+v", infos)
		}
		client := &http.Client{
			Timeout: 5 * time.Second,
			Transport: &http.Transport{
				TLSClientConfig:   &tls.Config{RootCAs: pool, NextProtos: []string{"h2", "http/1.1"}},
				ForceAttemptHTTP2: true,
			},
		}
		resp, err := client.Get("https://" + h.Addrs()[0].String() + "/proto")
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.ProtoMajor != 2 || resp.TLS == nil || resp.TLS.Version < tls.VersionTLS12 {
			t.Fatalf("expected HTTP/2 over TLS 1.2+, got proto=%s tls=%+v", resp.Proto, resp.TLS)
		}
		if string(body) != "HTTP/2.0" {
			t.Fatalf("handler saw proto %q, want HTTP/2.0", body)
		}
	})

	t.Run("ListenTLSContext with cert and key files", func(t *testing.T) {
		app := forest.New(nil, forest.WithLogger(discardLogger()))
		app.Router().GET("/ok", func(c *forest.Ctx) error { return c.Text(200, "tls-files") })
		h, err := app.Start(t.Context(), forest.ListenerConfig{
			Addr:     "127.0.0.1:0",
			CertFile: certFile,
			KeyFile:  keyFile,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = h.Shutdown(t.Context())
			_ = h.Wait()
		}()
		client := &http.Client{
			Timeout: 5 * time.Second,
			Transport: &http.Transport{
				TLSClientConfig:   &tls.Config{RootCAs: pool},
				ForceAttemptHTTP2: true,
			},
		}
		resp, err := client.Get("https://" + h.Addrs()[0].String() + "/ok")
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.ProtoMajor != 2 || string(body) != "tls-files" {
			t.Fatalf("proto=%s body=%q", resp.Proto, body)
		}
	})

	t.Run("DisableHTTP2 forces HTTP/1.1 over TLS", func(t *testing.T) {
		app := forest.New(nil, forest.WithLogger(discardLogger()))
		app.Router().GET("/proto", func(c *forest.Ctx) error { return c.Text(200, c.Request().Proto) })
		h, err := app.Start(t.Context(), forest.ListenerConfig{
			Addr:         "127.0.0.1:0",
			TLSConfig:    &tls.Config{Certificates: []tls.Certificate{tlsCert}},
			DisableHTTP2: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = h.Shutdown(t.Context())
			_ = h.Wait()
		}()
		client := &http.Client{
			Timeout: 5 * time.Second,
			Transport: &http.Transport{
				TLSClientConfig:   &tls.Config{RootCAs: pool, NextProtos: []string{"h2", "http/1.1"}},
				ForceAttemptHTTP2: true,
			},
		}
		resp, err := client.Get("https://" + h.Addrs()[0].String() + "/proto")
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.ProtoMajor != 1 || string(body) != "HTTP/1.1" {
			t.Fatalf("expected HTTP/1.1, got proto=%s body=%q", resp.Proto, body)
		}
	})

	t.Run("TLS with fastengine negotiates HTTP/1.1 cleanly", func(t *testing.T) {
		app := forest.New(nil,
			forest.WithLogger(discardLogger()),
			forest.WithHTTPEngine(fastengine.New()),
		)
		app.Router().GET("/fast-tls", func(c *forest.Ctx) error { return c.Text(200, "fast-tls-ok") })
		h, err := app.Start(t.Context(), forest.ListenerConfig{
			Addr:      "127.0.0.1:0",
			TLSConfig: &tls.Config{Certificates: []tls.Certificate{tlsCert}},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = h.Shutdown(t.Context())
			_ = h.Wait()
		}()
		client := &http.Client{
			Timeout: 5 * time.Second,
			Transport: &http.Transport{
				TLSClientConfig:   &tls.Config{RootCAs: pool, NextProtos: []string{"h2", "http/1.1"}},
				ForceAttemptHTTP2: true,
			},
		}
		resp, err := client.Get("https://" + h.Addrs()[0].String() + "/fast-tls")
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.ProtoMajor != 1 || string(body) != "fast-tls-ok" {
			t.Fatalf("expected HTTP/1.1 fast-tls-ok, got proto=%s body=%q", resp.Proto, body)
		}
	})
}

func TestExplicitH2C(t *testing.T) {
	newH2CClient := func() *http.Client {
		p := new(http.Protocols)
		p.SetUnencryptedHTTP2(true)
		return &http.Client{
			Timeout:   5 * time.Second,
			Transport: &http.Transport{Protocols: p},
		}
	}

	t.Run("disabled by default on plaintext listener", func(t *testing.T) {
		app := forest.New(nil, forest.WithLogger(discardLogger()))
		app.Router().GET("/ping", func(c *forest.Ctx) error { return c.Text(200, c.Request().Proto) })
		h, err := app.Start(t.Context(), forest.ListenerConfig{Addr: "127.0.0.1:0"})
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = h.Shutdown(t.Context())
			_ = h.Wait()
		}()
		// Plain HTTP/1.1 succeeds.
		resp, err := (&http.Client{Timeout: 3 * time.Second}).Get("http://" + h.Addrs()[0].String() + "/ping")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 || resp.ProtoMajor != 1 {
			t.Fatalf("http/1.1 failed: %s %d", resp.Proto, resp.StatusCode)
		}
		// Unencrypted HTTP/2 must fail when EnableH2C is false.
		h2Resp, err := newH2CClient().Get("http://" + h.Addrs()[0].String() + "/ping")
		if err == nil {
			h2Resp.Body.Close()
			t.Fatalf("expected h2c rejected by default, got %s %d", h2Resp.Proto, h2Resp.StatusCode)
		}
	})

	t.Run("enabled explicitly serves both HTTP/2 and HTTP/1.1", func(t *testing.T) {
		app := forest.New(nil, forest.WithLogger(discardLogger()))
		app.Router().GET("/ping", func(c *forest.Ctx) error { return c.Text(200, c.Request().Proto) })
		h, err := app.Start(t.Context(), forest.ListenerConfig{Addr: "127.0.0.1:0", EnableH2C: true})
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = h.Shutdown(t.Context())
			_ = h.Wait()
		}()
		if !h.Listeners()[0].H2C {
			t.Fatal("expected H2C=true in ListenerInfo")
		}
		addr := "http://" + h.Addrs()[0].String() + "/ping"

		// Unencrypted HTTP/2 succeeds.
		h2Resp, err := newH2CClient().Get(addr)
		if err != nil {
			t.Fatalf("h2c request failed: %v", err)
		}
		body, _ := io.ReadAll(h2Resp.Body)
		h2Resp.Body.Close()
		if h2Resp.ProtoMajor != 2 || string(body) != "HTTP/2.0" {
			t.Fatalf("expected HTTP/2.0, got proto=%s body=%q", h2Resp.Proto, body)
		}

		// HTTP/1.1 also succeeds on the same listener.
		h1Resp, err := (&http.Client{Timeout: 3 * time.Second}).Get(addr)
		if err != nil {
			t.Fatalf("http/1.1 request failed: %v", err)
		}
		body1, _ := io.ReadAll(h1Resp.Body)
		h1Resp.Body.Close()
		if h1Resp.ProtoMajor != 1 || string(body1) != "HTTP/1.1" {
			t.Fatalf("expected HTTP/1.1, got proto=%s body=%q", h1Resp.Proto, body1)
		}
	})

	t.Run("EnableH2C conflicts with TLS and fastengine", func(t *testing.T) {
		tlsCert, _, _, _ := generateTestTLS(t)
		app := forest.New(nil, forest.WithLogger(discardLogger()))
		_, err := app.Start(t.Context(), forest.ListenerConfig{
			Addr:      "127.0.0.1:0",
			TLSConfig: &tls.Config{Certificates: []tls.Certificate{tlsCert}},
			EnableH2C: true,
		})
		if err == nil {
			t.Fatal("expected error combining TLS and EnableH2C")
		}

		fastApp := forest.New(nil,
			forest.WithLogger(discardLogger()),
			forest.WithHTTPEngine(fastengine.New()),
		)
		_, err = fastApp.Start(t.Context(), forest.ListenerConfig{
			Addr:      "127.0.0.1:0",
			EnableH2C: true,
		})
		if !errors.Is(err, forest.ErrH2CUnsupported) {
			t.Fatalf("expected ErrH2CUnsupported, got %v", err)
		}
	})
}

func unixHTTPClient(sockPath string) *http.Client {
	return &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sockPath)
			},
		},
	}
}

func TestUnixSocketListener(t *testing.T) {
	for _, engineName := range []string{"net/http", "fastengine"} {
		t.Run(engineName, func(t *testing.T) {
			dir := shortTempDir(t)
			sock := filepath.Join(dir, "app.sock")
			var opts []forest.Option
			opts = append(opts, forest.WithLogger(discardLogger()))
			if engineName == "fastengine" {
				opts = append(opts, forest.WithHTTPEngine(fastengine.New()))
			}
			app := forest.New(nil, opts...)
			app.Router().GET("/hello", func(c *forest.Ctx) error { return c.Text(200, "unix-ok") })

			h, err := app.Start(t.Context(), forest.ListenerConfig{
				Network:    "unix",
				Addr:       sock,
				SocketMode: 0o600,
			})
			if err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(sock)
			if err != nil {
				t.Fatalf("stat unix socket: %v", err)
			}
			if perm := info.Mode().Perm(); perm != 0o600 {
				t.Fatalf("socket mode = %o, want 0600", perm)
			}

			resp, err := unixHTTPClient(sock).Get("http://unix/hello")
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 200 || string(body) != "unix-ok" {
				t.Fatalf("got %d %q", resp.StatusCode, body)
			}

			if err := h.Shutdown(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := h.Wait(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(sock); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected unix socket removed on shutdown, stat err = %v", err)
			}
		})
	}

	t.Run("stale socket cleaned, live socket and regular file protected", func(t *testing.T) {
		dir := shortTempDir(t)

		// 1. Regular file must NEVER be unlinked.
		regFile := filepath.Join(dir, "regular")
		if err := os.WriteFile(regFile, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		app1 := forest.New(nil, forest.WithLogger(discardLogger()))
		if _, err := app1.Start(t.Context(), forest.ListenerConfig{Network: "unix", Addr: regFile}); err == nil {
			t.Fatal("expected error when socket path is a regular file")
		}
		if data, err := os.ReadFile(regFile); err != nil || string(data) != "keep" {
			t.Fatalf("regular file was disturbed: err=%v data=%q", err, data)
		}

		// 2. Stale socket (closed listener with KeepSocketFile) is replaced cleanly.
		staleSock := filepath.Join(dir, "stale.sock")
		rawLn, err := net.Listen("unix", staleSock)
		if err != nil {
			t.Fatal(err)
		}
		rawLn.(*net.UnixListener).SetUnlinkOnClose(false)
		_ = rawLn.Close()

		app2 := forest.New(nil, forest.WithLogger(discardLogger()))
		app2.Router().GET("/ok", func(c *forest.Ctx) error { return c.Text(200, "rebound") })
		h2, err := app2.Start(t.Context(), forest.ListenerConfig{Network: "unix", Addr: staleSock, KeepSocketFile: true})
		if err != nil {
			t.Fatalf("failed to replace stale socket: %v", err)
		}

		// 3. While app2 is live, app3 MUST fail and NOT steal app2's socket.
		app3 := forest.New(nil, forest.WithLogger(discardLogger()))
		if _, err := app3.Start(t.Context(), forest.ListenerConfig{Network: "unix", Addr: staleSock}); err == nil {
			t.Fatal("expected error binding already-live unix socket")
		}

		resp, err := unixHTTPClient(staleSock).Get("http://unix/ok")
		if err != nil {
			t.Fatalf("live unix socket broken after conflict attempt: %v", err)
		}
		resp.Body.Close()

		_ = h2.Shutdown(t.Context())
		_ = h2.Wait()
		// KeepSocketFile: true should preserve the file.
		if _, err := os.Lstat(staleSock); err != nil {
			t.Fatalf("KeepSocketFile should preserve socket file: %v", err)
		}
	})
}

func TestMultipleListenersCoordinatedDrainAndHooksOnce(t *testing.T) {
	tlsCert, pool, _, _ := generateTestTLS(t)
	dir := shortTempDir(t)
	sock := filepath.Join(dir, "multi.sock")

	var beforeCnt, destroyCnt, appShutCnt atomic.Int32
	mod := forest.NewModule("multi").
		OnShutdown(func(context.Context, *forest.Container) error {
			beforeCnt.Add(1)
			return nil
		}).
		OnDestroy(func(context.Context, *forest.Container) error {
			destroyCnt.Add(1)
			return nil
		}).
		OnAppShutdown(func(context.Context, *forest.Container, string) error {
			appShutCnt.Add(1)
			return nil
		})

	app := forest.New([]*forest.Module{mod}, forest.WithLogger(discardLogger()))
	var inflightEntered atomic.Int32
	bothEntered := make(chan struct{})
	release := make(chan struct{})
	app.Router().GET("/hold", func(c *forest.Ctx) error {
		if inflightEntered.Add(1) == 2 {
			close(bothEntered)
		}
		<-release
		return c.Text(200, "done:"+c.Query("src"))
	})
	app.Router().GET("/fast", func(c *forest.Ctx) error {
		return c.Text(200, "fast:"+c.Query("src"))
	})

	h, err := app.Start(t.Context(),
		forest.ListenerConfig{Name: "https", Addr: "127.0.0.1:0", TLSConfig: &tls.Config{Certificates: []tls.Certificate{tlsCert}}},
		forest.ListenerConfig{Name: "unix", Network: "unix", Addr: sock},
		forest.ListenerConfig{Name: "fast", Addr: "127.0.0.1:0", Engine: fastengine.New()},
	)
	if err != nil {
		t.Fatal(err)
	}
	infos := h.Listeners()
	if len(infos) != 3 || infos[0].Name != "https" || infos[1].Name != "unix" || infos[2].Name != "fast" {
		t.Fatalf("unexpected listeners: %+v", infos)
	}

	tlsClient := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig:   &tls.Config{RootCAs: pool},
			ForceAttemptHTTP2: true,
		},
	}
	defer tlsClient.CloseIdleConnections()
	uClient := unixHTTPClient(sock)
	defer uClient.CloseIdleConnections()
	fastClient := &http.Client{Timeout: 5 * time.Second}
	defer fastClient.CloseIdleConnections()

	// Concurrent traffic across all three listeners.
	var trafficWG sync.WaitGroup
	for range 8 {
		trafficWG.Go(func() {
			r1, err := tlsClient.Get("https://" + infos[0].Addr.String() + "/fast?src=tls")
			if err != nil {
				t.Error(err)
				return
			}
			b1, _ := io.ReadAll(r1.Body)
			r1.Body.Close()
			if r1.ProtoMajor != 2 || string(b1) != "fast:tls" {
				t.Errorf("tls got %s %q", r1.Proto, b1)
			}
		})
		trafficWG.Go(func() {
			r2, err := uClient.Get("http://unix/fast?src=unix")
			if err != nil {
				t.Error(err)
				return
			}
			b2, _ := io.ReadAll(r2.Body)
			r2.Body.Close()
			if string(b2) != "fast:unix" {
				t.Errorf("unix got %q", b2)
			}
		})
		trafficWG.Go(func() {
			r3, err := fastClient.Get("http://" + infos[2].Addr.String() + "/fast?src=fast")
			if err != nil {
				t.Error(err)
				return
			}
			b3, _ := io.ReadAll(r3.Body)
			r3.Body.Close()
			if string(b3) != "fast:fast" {
				t.Errorf("fast got %q", b3)
			}
		})
	}
	trafficWG.Wait()

	// Start in-flight requests on two listeners simultaneously and drain them together.
	resCh := make(chan string, 2)
	go func() {
		r, err := tlsClient.Get("https://" + infos[0].Addr.String() + "/hold?src=tls")
		if err != nil {
			resCh <- "ERR:" + err.Error()
			return
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		resCh <- string(b)
	}()
	go func() {
		r, err := fastClient.Get("http://" + infos[2].Addr.String() + "/hold?src=fast")
		if err != nil {
			resCh <- "ERR:" + err.Error()
			return
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		resCh <- string(b)
	}()

	select {
	case <-bothEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("in-flight requests did not both enter handlers")
	}

	shutdownDone := make(chan error, 1)
	go func() {
		shutdownDone <- h.Shutdown(t.Context())
	}()

	time.Sleep(30 * time.Millisecond)
	if destroyCnt.Load() != 0 {
		t.Fatal("OnModuleDestroy ran while requests were still draining")
	}
	close(release)

	got := []string{<-resCh, <-resCh}
	slices.Sort(got)
	if !slices.Equal(got, []string{"done:fast", "done:tls"}) {
		t.Fatalf("drained responses = %v", got)
	}
	// Release idle client connections once active requests have drained.
	tlsClient.CloseIdleConnections()
	uClient.CloseIdleConnections()
	fastClient.CloseIdleConnections()
	if err := <-shutdownDone; err != nil {
		t.Fatalf("Shutdown returned %v", err)
	}
	if err := h.Wait(); err != nil {
		t.Fatalf("Wait returned %v", err)
	}
	// Repeat Wait and Close must be idempotent.
	if err := h.Wait(); err != nil {
		t.Fatalf("repeat Wait returned %v", err)
	}
	if beforeCnt.Load() != 1 || destroyCnt.Load() != 1 || appShutCnt.Load() != 1 {
		t.Fatalf("shutdown hooks ran more than once: before=%d destroy=%d app=%d",
			beforeCnt.Load(), destroyCnt.Load(), appShutCnt.Load())
	}
}

func TestMultipleListenersBindRollback(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()

	app := forest.New(nil, forest.WithLogger(discardLogger()))
	_, err = app.Start(t.Context(),
		forest.ListenerConfig{Addr: "127.0.0.1:0"},
		forest.ListenerConfig{Addr: busy.Addr().String()},
	)
	if err == nil {
		t.Fatal("expected bind failure on busy port")
	}
	if app.IsShuttingDown() {
		t.Fatal("bind failure should leave app retryable")
	}
	// Retry succeeds.
	h, err := app.Start(t.Context(), forest.ListenerConfig{Addr: "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("retry after bind rollback failed: %v", err)
	}
	_ = h.Shutdown(t.Context())
	_ = h.Wait()
}

func TestMultipleListenersPeerFailureDrainsHealthyListener(t *testing.T) {
	failErr := errors.New("listener one crashed")
	var destroyCnt atomic.Int32
	mod := forest.NewModule("peerfail").OnDestroy(func(context.Context, *forest.Container) error {
		destroyCnt.Add(1)
		return nil
	})
	app := forest.New([]*forest.Module{mod}, forest.WithLogger(discardLogger()))
	app.Router().GET("/ok", func(c *forest.Ctx) error { return c.Text(200, "ok") })

	triggerFail := make(chan struct{})
	failingEngine := engineFunc(func(forest.HTTPServerConfig) (forest.HTTPServer, error) {
		return stubServer{
			serve: func(ln net.Listener) error {
				<-triggerFail
				return failErr
			},
			shutdown: func(context.Context) error { return nil },
		}, nil
	})

	h, err := app.Start(t.Context(),
		forest.ListenerConfig{Name: "failing", Addr: "127.0.0.1:0", Engine: failingEngine},
		forest.ListenerConfig{Name: "healthy", Addr: "127.0.0.1:0"},
	)
	if err != nil {
		t.Fatal(err)
	}

	// Healthy listener serves normally before peer fails.
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Get("http://" + h.Addrs()[1].String() + "/ok")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("healthy listener returned %d", resp.StatusCode)
	}

	close(triggerFail)
	if err := h.Wait(); !errors.Is(err, failErr) {
		t.Fatalf("expected failErr from Wait, got %v", err)
	}
	if !app.IsShuttingDown() || destroyCnt.Load() != 1 {
		t.Fatalf("expected coordinated shutdown once: shuttingDown=%v destroy=%d", app.IsShuttingDown(), destroyCnt.Load())
	}
}

func TestConvenienceListenTLSAndUnixMethods(t *testing.T) {
	tlsCert, pool, certFile, keyFile := generateTestTLS(t)

	t.Run("ListenTLSConfig nil rejected", func(t *testing.T) {
		app := forest.New(nil, forest.WithLogger(discardLogger()))
		if err := app.ListenTLSConfig(t.Context(), "127.0.0.1:0", nil); err == nil {
			t.Fatal("expected error for nil tls.Config")
		}
	})

	t.Run("ListenTLSContext and ListenTLSConfig lifecycle", func(t *testing.T) {
		for _, mode := range []string{"files", "config"} {
			t.Run(mode, func(t *testing.T) {
				// Pick an available port then close to test ListenTLS* directly.
				probe, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				addr := probe.Addr().String()
				_ = probe.Close()

				app := forest.New(nil, forest.WithLogger(discardLogger()))
				app.Router().GET("/ping", func(c *forest.Ctx) error { return c.Text(200, mode) })
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				go func() {
					if mode == "files" {
						done <- app.ListenTLSContext(ctx, addr, certFile, keyFile)
					} else {
						done <- app.ListenTLSConfig(ctx, addr, &tls.Config{Certificates: []tls.Certificate{tlsCert}})
					}
				}()

				client := &http.Client{
					Timeout: 2 * time.Second,
					Transport: &http.Transport{
						TLSClientConfig:   &tls.Config{RootCAs: pool},
						ForceAttemptHTTP2: true,
					},
				}
				var resp *http.Response
				deadline := time.Now().Add(3 * time.Second)
				for time.Now().Before(deadline) {
					resp, err = client.Get("https://" + addr + "/ping")
					if err == nil {
						break
					}
					time.Sleep(15 * time.Millisecond)
				}
				if err != nil {
					t.Fatalf("ListenTLS (%s) unreachable: %v", mode, err)
				}
				body, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if resp.ProtoMajor != 2 || string(body) != mode {
					t.Fatalf("got proto=%s body=%q", resp.Proto, body)
				}
				cancel()
				if err := <-done; err != nil {
					t.Fatalf("ListenTLS (%s) exit err: %v", mode, err)
				}
			})
		}
	})

	t.Run("ListenUnixContext lifecycle", func(t *testing.T) {
		dir := shortTempDir(t)
		sock := filepath.Join(dir, "direct.sock")
		app := forest.New(nil, forest.WithLogger(discardLogger()))
		app.Router().GET("/ping", func(c *forest.Ctx) error { return c.Text(200, "unix-direct") })
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- app.ListenUnixContext(ctx, sock) }()

		client := unixHTTPClient(sock)
		var resp *http.Response
		var err error
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			resp, err = client.Get("http://unix/ping")
			if err == nil {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if err != nil {
			t.Fatalf("ListenUnixContext unreachable: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(body) != "unix-direct" {
			t.Fatalf("got %q", body)
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("ListenUnixContext exit err: %v", err)
		}
	})
}

func TestPauseAndResume(t *testing.T) {
	for _, engineName := range []string{"net/http", "fastengine"} {
		t.Run(engineName, func(t *testing.T) {
			var opts []forest.Option
			opts = append(opts, forest.WithLogger(discardLogger()))
			if engineName == "fastengine" {
				opts = append(opts, forest.WithHTTPEngine(fastengine.New()))
			}
			app := forest.New(nil, opts...)

			var hits atomic.Int32
			inflightEntered := make(chan struct{})
			inflightRelease := make(chan struct{})
			app.Router().GET("/ping", func(c *forest.Ctx) error {
				hits.Add(1)
				return c.Text(200, "pong")
			})
			app.Router().GET("/hold", func(c *forest.Ctx) error {
				close(inflightEntered)
				<-inflightRelease
				return c.Text(200, "held")
			})

			h, err := app.Start(t.Context(), forest.ListenerConfig{Addr: "127.0.0.1:0"})
			if err != nil {
				t.Fatal(err)
			}
			base := "http://" + h.Addrs()[0].String()

			newClient := func() *http.Client {
				return &http.Client{
					Timeout:   5 * time.Second,
					Transport: &http.Transport{DisableKeepAlives: true},
				}
			}

			// Start an in-flight request before pausing.
			holdDone := make(chan string, 1)
			go func() {
				resp, err := newClient().Get(base + "/hold")
				if err != nil {
					holdDone <- "ERR:" + err.Error()
					return
				}
				b, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				holdDone <- string(b)
			}()
			<-inflightEntered

			// Pause new connections.
			h.Pause()
			if !h.IsPaused() {
				t.Fatal("expected IsPaused() == true")
			}

			// New connection must wait until Resume without reaching handler.
			queuedDone := make(chan string, 1)
			go func() {
				resp, err := newClient().Get(base + "/ping")
				if err != nil {
					queuedDone <- "ERR:" + err.Error()
					return
				}
				b, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				queuedDone <- string(b)
			}()

			time.Sleep(60 * time.Millisecond)
			if got := hits.Load(); got != 0 {
				t.Fatalf("handler ran %d times while paused", got)
			}

			// Existing in-flight request completes normally while paused.
			close(inflightRelease)
			if got := <-holdDone; got != "held" {
				t.Fatalf("in-flight request failed while paused: %q", got)
			}

			// Still paused -> queued request still has not run.
			if got := hits.Load(); got != 0 {
				t.Fatalf("queued request ran while still paused")
			}

			// Resume -> queued request completes.
			h.Resume()
			if h.IsPaused() {
				t.Fatal("expected IsPaused() == false")
			}
			select {
			case got := <-queuedDone:
				if got != "pong" {
					t.Fatalf("queued request got %q, want pong", got)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("queued request did not complete after Resume")
			}

			// Shutdown while paused must complete promptly without hanging.
			h.Pause()
			shutCtx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			if err := h.Shutdown(shutCtx); err != nil {
				t.Fatalf("Shutdown while paused failed: %v", err)
			}
			if err := h.Wait(); err != nil {
				t.Fatalf("Wait after paused shutdown failed: %v", err)
			}
		})
	}
}

func TestServerConfigValidationAndStandaloneCompatibility(t *testing.T) {
	badApp := forest.New(nil, forest.WithServerConfig(forest.ServerConfig{IdleTimeout: -time.Second}))
	if err := badApp.Init(t.Context()); err == nil || !strings.Contains(err.Error(), "IdleTimeout") {
		t.Fatalf("expected IdleTimeout validation error, got %v", err)
	}

	// Standalone external http.Server (httptest.NewServer) remains fully compatible.
	app := forest.New(nil,
		forest.WithLogger(discardLogger()),
		forest.WithServerConfig(forest.ServerConfig{
			ReadHeaderTimeout: 5 * time.Second,
			IdleTimeout:       30 * time.Second,
			MaxHeaderBytes:    64 << 10,
		}),
	)
	app.Router().GET("/hi", func(c *forest.Ctx) error { return c.Text(200, "standalone-http") })
	ts := httptest.NewServer(app)
	defer ts.Close()
	defer app.Close(t.Context())

	resp, err := ts.Client().Get(ts.URL + "/hi")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "standalone-http" {
		t.Fatalf("got %d %q", resp.StatusCode, body)
	}
}

type fullConfigEngine struct {
	fn func(forest.HTTPServerConfig) (forest.HTTPServer, error)
}

func (e fullConfigEngine) NewServer(cfg forest.HTTPServerConfig) (forest.HTTPServer, error) {
	return e.fn(cfg)
}
func (fullConfigEngine) SupportsServerConfig() bool { return true }

func TestReviewRegressions(t *testing.T) {
	tlsCert, pool, certFile, keyFile := generateTestTLS(t)

	t.Run("Unix socket permission error does not unlink socket", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root ignores chmod 000 on unix sockets")
		}
		dir := shortTempDir(t)
		sock := filepath.Join(dir, "noperm.sock")
		rawLn, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		defer rawLn.Close()
		if err := os.Chmod(sock, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(sock, 0o600) })

		app := forest.New(nil, forest.WithLogger(discardLogger()))
		if _, err := app.Start(t.Context(), forest.ListenerConfig{Network: "unix", Addr: sock}); err == nil {
			t.Fatal("expected error probing unreadable unix socket")
		}
		if _, err := os.Lstat(sock); err != nil {
			t.Fatalf("unreadable unix socket must not be unlinked: %v", err)
		}
	})

	t.Run("TLS requires a certificate source", func(t *testing.T) {
		app := forest.New(nil, forest.WithLogger(discardLogger()))
		if _, err := app.Start(t.Context(), forest.ListenerConfig{
			Addr:      "127.0.0.1:0",
			TLSConfig: &tls.Config{},
		}); err == nil || !strings.Contains(err.Error(), "certificate") && !strings.Contains(err.Error(), "Certificates") {
			t.Fatalf("expected missing certificate error, got %v", err)
		}
		if _, err := app.Start(t.Context(), forest.ListenerConfig{
			Addr: "127.0.0.1:0",
			TLS:  true,
		}); err == nil {
			t.Fatal("expected error for TLS: true without certificate source")
		}
	})

	t.Run("strip h2 when disabled or unsupported while preserving custom ALPN", func(t *testing.T) {
		origProtos := []string{"h2", "custom/1", "http/1.1"}
		callerTLS := &tls.Config{
			Certificates: []tls.Certificate{tlsCert},
			NextProtos:   append([]string(nil), origProtos...),
		}

		// 1. Standard server with DisableHTTP2: strips "h2", preserves "custom/1" and "http/1.1".
		app1 := forest.New(nil, forest.WithLogger(discardLogger()))
		app1.Router().GET("/ok", func(c *forest.Ctx) error { return c.Text(200, c.Request().Proto) })
		h1, err := app1.Start(t.Context(), forest.ListenerConfig{
			Addr:         "127.0.0.1:0",
			TLSConfig:    callerTLS,
			DisableHTTP2: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = h1.Shutdown(t.Context())
			_ = h1.Wait()
		}()
		if !slices.Equal(callerTLS.NextProtos, origProtos) {
			t.Fatalf("caller tls.Config.NextProtos was mutated: %v", callerTLS.NextProtos)
		}
		// Raw TLS dial advertising ["h2", "custom/1"] must negotiate "custom/1" (h2 stripped, custom preserved).
		conn, err := tls.Dial("tcp", h1.Addrs()[0].String(), &tls.Config{
			RootCAs:    pool,
			NextProtos: []string{"h2", "custom/1"},
		})
		if err != nil {
			t.Fatal(err)
		}
		gotProto := conn.ConnectionState().NegotiatedProtocol
		_ = conn.Close()
		if gotProto != "custom/1" {
			t.Fatalf("expected custom/1 ALPN preserved and h2 stripped, got %q", gotProto)
		}

		// 2. Custom engine (fastengine): strips "h2", preserves "custom/1" and "http/1.1".
		var seenNextProtos []string
		spyEngine := engineFunc(func(cfg forest.HTTPServerConfig) (forest.HTTPServer, error) {
			if cfg.TLSConfig != nil {
				seenNextProtos = append([]string(nil), cfg.TLSConfig.NextProtos...)
			}
			return fastengine.New().NewServer(cfg)
		})
		app2 := forest.New(nil, forest.WithLogger(discardLogger()), forest.WithHTTPEngine(spyEngine))
		h2, err := app2.Start(t.Context(), forest.ListenerConfig{
			Addr:      "127.0.0.1:0",
			TLSConfig: callerTLS,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = h2.Shutdown(t.Context())
			_ = h2.Wait()
		}()
		if !slices.Equal(seenNextProtos, []string{"custom/1", "http/1.1"}) {
			t.Fatalf("custom engine NextProtos = %v, want [custom/1 http/1.1]", seenNextProtos)
		}
	})

	t.Run("caller-supplied TLS listener and mixed plain plus TLS with server-level config", func(t *testing.T) {
		suppliedTLS, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
			Certificates: []tls.Certificate{tlsCert},
			NextProtos:   []string{"h2", "http/1.1"},
		})
		if err != nil {
			t.Fatal(err)
		}

		app := forest.New(nil,
			forest.WithLogger(discardLogger()),
			forest.WithServerConfig(forest.ServerConfig{
				TLSConfig: &tls.Config{Certificates: []tls.Certificate{tlsCert}},
			}),
		)
		app.Router().GET("/who", func(c *forest.Ctx) error {
			return c.Text(200, c.Request().Proto)
		})

		// Validation checks.
		if _, err := app.Start(t.Context(), forest.ListenerConfig{
			Addr:       "127.0.0.1:0",
			DisableTLS: true,
			CertFile:   certFile,
			KeyFile:    keyFile,
		}); err == nil {
			t.Fatal("expected error combining DisableTLS and CertFile/KeyFile")
		}
		if _, err := app.Start(t.Context(), forest.ListenerConfig{
			Listener:  suppliedTLS,
			TLS:       true,
			TLSConfig: &tls.Config{Certificates: []tls.Certificate{tlsCert}},
		}); err == nil {
			t.Fatal("expected error combining caller-supplied TLS:true with TLSConfig")
		}

		// Mix: (1) caller-supplied TLS listener, (2) inherited server-level TLS listener,
		// (3) plaintext h2c listener opted out via DisableTLS: true.
		h, err := app.Start(t.Context(),
			forest.ListenerConfig{Name: "supplied-tls", Listener: suppliedTLS, TLS: true},
			forest.ListenerConfig{Name: "default-tls", Addr: "127.0.0.1:0"},
			forest.ListenerConfig{Name: "plain-h2c", Addr: "127.0.0.1:0", DisableTLS: true, EnableH2C: true},
		)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = h.Shutdown(t.Context())
			_ = h.Wait()
		}()

		infos := h.Listeners()
		if !infos[0].TLS || !infos[1].TLS || infos[2].TLS || !infos[2].H2C {
			t.Fatalf("unexpected mixed listener infos: %+v", infos)
		}

		tlsClient := &http.Client{
			Timeout: 5 * time.Second,
			Transport: &http.Transport{
				TLSClientConfig:   &tls.Config{RootCAs: pool},
				ForceAttemptHTTP2: true,
			},
		}
		defer tlsClient.CloseIdleConnections()
		for _, idx := range []int{0, 1} {
			resp, err := tlsClient.Get("https://" + infos[idx].Addr.String() + "/who")
			if err != nil {
				t.Fatalf("listener %s failed: %v", infos[idx].Name, err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.ProtoMajor != 2 || string(body) != "HTTP/2.0" {
				t.Fatalf("listener %s got proto=%s body=%q", infos[idx].Name, resp.Proto, body)
			}
		}

		h2cProtos := new(http.Protocols)
		h2cProtos.SetUnencryptedHTTP2(true)
		h2cClient := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Protocols: h2cProtos}}
		defer h2cClient.CloseIdleConnections()
		resp, err := h2cClient.Get("http://" + infos[2].Addr.String() + "/who")
		if err != nil {
			t.Fatalf("plain-h2c listener failed: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.ProtoMajor != 2 || string(body) != "HTTP/2.0" {
			t.Fatalf("plain-h2c got proto=%s body=%q", resp.Proto, body)
		}
	})

	t.Run("unsupported ServerConfig options fail explicitly on custom engines", func(t *testing.T) {
		unsupportedCases := []struct {
			name string
			cfg  forest.ServerConfig
		}{
			{"ReadTimeout", forest.ServerConfig{ReadTimeout: time.Second}},
			{"WriteTimeout", forest.ServerConfig{WriteTimeout: time.Second}},
			{"IdleTimeout", forest.ServerConfig{IdleTimeout: time.Second}},
			{"DisableIdleTimeout", forest.ServerConfig{DisableIdleTimeout: true}},
			{"MaxHeaderBytes", forest.ServerConfig{MaxHeaderBytes: 4096}},
			{"HTTP2", forest.ServerConfig{HTTP2: &http.HTTP2Config{MaxConcurrentStreams: 64}}},
			{"BaseContext", forest.ServerConfig{BaseContext: func(net.Listener) context.Context { return context.Background() }}},
			{"ConnContext", forest.ServerConfig{ConnContext: func(ctx context.Context, _ net.Conn) context.Context { return ctx }}},
			{"ConnState", forest.ServerConfig{ConnState: func(net.Conn, http.ConnState) {}}},
			{"DisableGeneralOptionsHandler", forest.ServerConfig{DisableGeneralOptionsHandler: true}},
		}
		for _, tc := range unsupportedCases {
			app := forest.New(nil,
				forest.WithLogger(discardLogger()),
				forest.WithHTTPEngine(fastengine.New()),
				forest.WithServerConfig(tc.cfg),
			)
			_, err := app.Start(t.Context(), forest.ListenerConfig{Addr: "127.0.0.1:0"})
			if !errors.Is(err, forest.ErrUnsupportedServerOption) || !strings.Contains(err.Error(), tc.name) {
				t.Fatalf("%s: expected ErrUnsupportedServerOption naming %s, got %v", tc.name, tc.name, err)
			}
		}

		// Honored options (ReadHeaderTimeout, TLSConfig, DisableHTTP2) succeed on custom engines.
		okApp := forest.New(nil,
			forest.WithLogger(discardLogger()),
			forest.WithHTTPEngine(fastengine.New()),
			forest.WithServerConfig(forest.ServerConfig{
				ReadHeaderTimeout: 2 * time.Second,
				TLSConfig:         &tls.Config{Certificates: []tls.Certificate{tlsCert}},
				DisableHTTP2:      true,
			}),
		)
		h, err := okApp.Start(t.Context(), forest.ListenerConfig{Addr: "127.0.0.1:0"})
		if err != nil {
			t.Fatalf("honored options should succeed on fastengine: %v", err)
		}
		_ = h.Shutdown(t.Context())
		_ = h.Wait()

		// A ServerConfigEngine opting in accepts all ServerConfig fields.
		var gotWriteTimeout time.Duration
		optIn := fullConfigEngine{fn: func(cfg forest.HTTPServerConfig) (forest.HTTPServer, error) {
			gotWriteTimeout = cfg.WriteTimeout
			return &http.Server{Handler: cfg.Handler}, nil
		}}
		optInApp := forest.New(nil,
			forest.WithLogger(discardLogger()),
			forest.WithHTTPEngine(optIn),
			forest.WithServerConfig(forest.ServerConfig{WriteTimeout: 7 * time.Second}),
		)
		h2, err := optInApp.Start(t.Context(), forest.ListenerConfig{Addr: "127.0.0.1:0"})
		if err != nil {
			t.Fatalf("ServerConfigEngine should accept ServerConfig: %v", err)
		}
		_ = h2.Shutdown(t.Context())
		_ = h2.Wait()
		if gotWriteTimeout != 7*time.Second {
			t.Fatalf("got WriteTimeout=%s, want 7s", gotWriteTimeout)
		}
	})
}
