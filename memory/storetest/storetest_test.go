package storetest_test

import (
	"testing"

	"github.com/nuulabhq/goforest/memory"
	"github.com/nuulabhq/goforest/memory/storetest"
)

func TestStoretestConformanceWithMemoryStore(t *testing.T) {
	storetest.Run(t, func(t *testing.T) memory.Store {
		t.Helper()
		return memory.NewInMemoryStore()
	})
}
