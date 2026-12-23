package orm

import (
	"context"
	"fmt"
	"sync/atomic"
)

// Factory generates test and seed entities with composable states and sequences
// (Laravel Eloquent Model Factory equivalent).
//
// Example:
//
//	userFactory := orm.NewFactory(userRepo, func(seq int) User {
//	    return User{Email: fmt.Sprintf("user%d@forest.dev", seq), Role: "member"}
//	})
//	admins, err := userFactory.State(func(u *User) { u.Role = "admin" }).CreateMany(ctx, 5)
type Factory[T any] struct {
	repo    *Repository[T]
	builder func(seq int) T
	states  []func(entity *T, seq int)
	seq     *atomic.Int64
}

// NewFactory creates a typed Model Factory bound to repo (repo may be nil if only Make/MakeMany is used).
func NewFactory[T any](repo *Repository[T], builder func(seq int) T) *Factory[T] {
	return &Factory[T]{
		repo:    repo,
		builder: builder,
		seq:     &atomic.Int64{},
	}
}

// State returns a derived Factory with an additional state modifier applied to each entity.
func (f *Factory[T]) State(fn func(entity *T)) *Factory[T] {
	return f.StateSeq(func(entity *T, _ int) { fn(entity) })
}

// StateSeq returns a derived Factory with a sequence-aware state modifier.
func (f *Factory[T]) StateSeq(fn func(entity *T, seq int)) *Factory[T] {
	nextStates := make([]func(*T, int), 0, len(f.states)+1)
	nextStates = append(nextStates, f.states...)
	nextStates = append(nextStates, fn)
	return &Factory[T]{
		repo:    f.repo,
		builder: f.builder,
		states:  nextStates,
		seq:     f.seq,
	}
}

// Make constructs a single in-memory entity without persisting it to the database.
func (f *Factory[T]) Make(overrides ...func(entity *T)) T {
	n := int(f.seq.Add(1))
	var item T
	if f.builder != nil {
		item = f.builder(n)
	}
	for _, st := range f.states {
		if st != nil {
			st(&item, n)
		}
	}
	for _, ov := range overrides {
		if ov != nil {
			ov(&item)
		}
	}
	return item
}

// MakeMany constructs count in-memory entities without persisting them.
func (f *Factory[T]) MakeMany(count int, overrides ...func(entity *T)) []T {
	if count <= 0 {
		return nil
	}
	out := make([]T, count)
	for i := 0; i < count; i++ {
		out[i] = f.Make(overrides...)
	}
	return out
}

// Create builds a single entity and inserts it into the database via repo.Create.
func (f *Factory[T]) Create(ctx context.Context, overrides ...func(entity *T)) (*T, error) {
	if f.repo == nil {
		return nil, fmt.Errorf("orm: factory has nil repository")
	}
	item := f.Make(overrides...)
	if err := f.repo.Create(ctx, &item); err != nil {
		return nil, err
	}
	return &item, nil
}

// CreateMany builds count entities and persists them via repo.Create in sequence.
func (f *Factory[T]) CreateMany(ctx context.Context, count int, overrides ...func(entity *T)) ([]T, error) {
	if f.repo == nil {
		return nil, fmt.Errorf("orm: factory has nil repository")
	}
	items := f.MakeMany(count, overrides...)
	for i := range items {
		if err := f.repo.Create(ctx, &items[i]); err != nil {
			return nil, fmt.Errorf("orm: factory CreateMany item %d: %w", i, err)
		}
	}
	return items, nil
}
