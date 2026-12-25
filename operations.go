package forest

import (
	"context"
	"errors"
)

// TransactionManager is implemented by *orm.Engine.
type TransactionManager interface {
	Transaction(context.Context, func(context.Context) error) error
}

// Transaction returns the callback's result only when the transaction
// succeeds. Use the callback context for all database operations. The
// manager owns commit, rollback and nested transaction behavior.
func Transaction[T any](ctx context.Context, db TransactionManager, fn func(context.Context) (T, error)) (T, error) {
	var value T
	if isNilValue(db) || fn == nil {
		return value, errors.New("forest: transaction requires a manager and callback")
	}
	err := db.Transaction(ctx, func(tx context.Context) error {
		var err error
		value, err = fn(tx)
		return err
	})
	if err != nil {
		var zero T
		return zero, err
	}
	return value, nil
}

// IdempotencyService is implemented by *idempotency.Service.
type IdempotencyService interface {
	ScopedInterceptor(scope func(*Ctx) string) Interceptor
}

// Idempotent installs a scoped idempotency interceptor. Pass an
// idempotency.NewService and a function returning the authenticated tenant
// and user identity. The service requires one Idempotency-Key on writes.
// Guards still run on every replay. Keep the lock TTL longer than the
// maximum write duration and use a shared store for multiple instances.
func Idempotent(service IdempotencyService, scope func(*Ctx) string) Interceptor {
	if isNilValue(service) || scope == nil {
		panic("forest: idempotency requires a service and a scope resolver")
	}
	return service.ScopedInterceptor(scope)
}
