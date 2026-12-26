package forest_test

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/nuulabhq/goforest"
)

func TestConcurrentProviderConstruction(t *testing.T) {
	type resource struct{ id int32 }
	for _, scoped := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			var calls atomic.Int32
			release := make(chan struct{})
			newResource := func() *resource {
				id := calls.Add(1)
				<-release
				return &resource{id}
			}
			root := forest.NewContainer()
			if scoped {
				root.Register(forest.ScopedProvider(newResource))
			} else {
				root.Register(forest.Provider(newResource))
			}
			one, two := root.Child(), root.Child()
			var wg sync.WaitGroup
			var results [16]*resource
			for i := range results {
				wg.Go(func() { results[i] = forest.MustResolve[*resource](one) })
			}
			synctest.Wait()
			close(release)
			wg.Wait()
			if calls.Load() != 1 {
				t.Fatalf("%d constructions in one scope", calls.Load())
			}
			for _, got := range results {
				if got != results[0] {
					t.Fatal("inconsistent instances")
				}
			}
			if different := forest.MustResolve[*resource](two) != results[0]; different != scoped {
				t.Fatalf("scoped=%t, different=%t", scoped, different)
			}
		})
	}
}

func TestConcurrentConstructorFailureAndRetry(t *testing.T) {
	type resource struct{}
	for _, panics := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			failure := errors.New("opening resource")
			var calls atomic.Int32
			release := make(chan struct{})
			scope := forest.NewContainer()
			scope.Register(forest.ScopedFactory(func(c *forest.Container) (*resource, error) {
				if !forest.Has[*resource](c) {
					t.Error("provider missing from view")
				}
				if calls.Add(1) == 1 {
					<-release
					if panics {
						panic(failure)
					}
					return nil, failure
				}
				return &resource{}, nil
			}))
			var wg sync.WaitGroup
			for range 3 {
				wg.Go(func() {
					if panics {
						defer func() {
							if recover() != failure {
								t.Error("missing panic")
							}
						}()
					}
					if _, err := forest.Resolve[*resource](scope); !errors.Is(err, failure) {
						t.Errorf("missing failure: %v", err)
					}
				})
			}
			synctest.Wait()
			close(release)
			wg.Wait()
			if v, err := forest.Resolve[*resource](scope); err != nil || v == nil || calls.Load() != 2 {
				t.Fatalf("retry: %v, %v, attempts %d", v, err, calls.Load())
			}
		})
	}
}

func TestConcurrentFactoryCycleReturnsError(t *testing.T) {
	type A struct{}
	type B struct{}
	synctest.Test(t, func(t *testing.T) {
		ready := make(chan struct{})
		scope := forest.NewContainer()
		scope.Register(
			forest.ScopedFactory(func(c *forest.Container) (*A, error) { <-ready; _, err := forest.Resolve[*B](c); return nil, err }),
			forest.Factory(func(c *forest.Container) (*B, error) { <-ready; _, err := forest.Resolve[*A](c); return nil, err }),
		)
		child := scope.Child()
		errs := make(chan error, 2)
		go func() { _, err := forest.Resolve[*A](child); errs <- err }()
		go func() { _, err := forest.Resolve[*B](child); errs <- err }()
		synctest.Wait()
		close(ready)
		for range 2 {
			if err := <-errs; err == nil || !strings.Contains(err.Error(), "circular dependency") {
				t.Fatalf("wanted circular dependency, got %v", err)
			}
		}
	})
}

func TestOverrideDuringConstruction(t *testing.T) {
	type service struct{ value string }
	synctest.Test(t, func(t *testing.T) {
		c := forest.NewContainer()
		ready := make(chan struct{})
		c.Register(forest.Provider(func() *service { <-ready; return &service{"old"} }))
		go forest.MustResolve[*service](c)
		synctest.Wait()
		replacement := &service{"new"}
		c.Override(forest.Value(replacement))
		close(ready)
		synctest.Wait()
		if got := forest.MustResolve[*service](c); got != replacement {
			t.Fatalf("stale completion: %+v", got)
		}
	})
}
