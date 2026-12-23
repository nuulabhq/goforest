package orm

import (
	"context"
	"reflect"
	"time"
)

// Lifecycle hook interfaces any model struct may optionally implement.

type BeforeCreater interface {
	BeforeCreate(ctx context.Context) error
}

type AfterCreater interface {
	AfterCreate(ctx context.Context) error
}

type BeforeUpdater interface {
	BeforeUpdate(ctx context.Context) error
}

type AfterUpdater interface {
	AfterUpdate(ctx context.Context) error
}

type BeforeDeleter interface {
	BeforeDelete(ctx context.Context) error
}

type AfterDeleter interface {
	AfterDelete(ctx context.Context) error
}

type AfterFinder interface {
	AfterFind(ctx context.Context) error
}

func runBeforeCreate(ctx context.Context, entity any) error {
	if h, ok := entity.(BeforeCreater); ok {
		return h.BeforeCreate(ctx)
	}
	return nil
}

func runAfterCreate(ctx context.Context, entity any) error {
	if h, ok := entity.(AfterCreater); ok {
		return h.AfterCreate(ctx)
	}
	return nil
}

func runBeforeUpdate(ctx context.Context, entity any) error {
	if h, ok := entity.(BeforeUpdater); ok {
		return h.BeforeUpdate(ctx)
	}
	return nil
}

func runAfterUpdate(ctx context.Context, entity any) error {
	if h, ok := entity.(AfterUpdater); ok {
		return h.AfterUpdate(ctx)
	}
	return nil
}

func runBeforeDelete(ctx context.Context, entity any) error {
	if h, ok := entity.(BeforeDeleter); ok {
		return h.BeforeDelete(ctx)
	}
	return nil
}

func runAfterDelete(ctx context.Context, entity any) error {
	if h, ok := entity.(AfterDeleter); ok {
		return h.AfterDelete(ctx)
	}
	return nil
}

func runAfterFindSlice(ctx context.Context, sliceVal reflect.Value) error {
	for i := 0; i < sliceVal.Len(); i++ {
		elem := sliceVal.Index(i)
		if elem.CanAddr() {
			if h, ok := elem.Addr().Interface().(AfterFinder); ok {
				if err := h.AfterFind(ctx); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func stampTime(fv reflect.Value, now time.Time) {
	if fv.Type() == reflect.TypeOf(time.Time{}) {
		fv.Set(reflect.ValueOf(now))
	} else if fv.Type() == reflect.TypeOf((*time.Time)(nil)) {
		t := now
		fv.Set(reflect.ValueOf(&t))
	}
}
