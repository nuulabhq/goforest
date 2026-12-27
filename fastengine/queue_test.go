package fastengine

import (
	"net/http"
	"testing"
	"testing/synctest"

	"github.com/nuulabhq/goforest"
)

func TestHandlerQueueShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		engine := Engine{MaxActiveHandlers: 1}
		httpServer, err := engine.NewServer(forest.HTTPServerConfig{Handler: http.NotFoundHandler()})
		if err != nil {
			t.Fatal(err)
		}
		s := httpServer.(*server)
		if !s.acquire() {
			t.Fatal("first request rejected")
		}
		defer s.release()
		result := make(chan bool, 1)
		go func() { result <- s.acquire() }()
		synctest.Wait()
		if len(result) != 0 {
			t.Fatal("request bypassed queue")
		}
		if err := s.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
		if <-result {
			t.Fatal("queued request entered handler during shutdown")
		}
		if err := s.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
}
