package cqrs_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/cqrs"
	"github.com/nuulabhq/goforest/events"
)

type createOrderCmd struct{ Item string }
type orderCreatedEvt struct{ OrderID string }
type sendReceiptCmd struct{ OrderID string }
type getOrderQuery struct{ OrderID string }

type orderAggregate struct {
	cqrs.AggregateRoot
	ID string
}

func TestCQRSCommandQueryBusAggregateAndSaga(t *testing.T) {
	ctx := t.Context()

	app := forest.New([]*forest.Module{
		events.Module(),
		cqrs.Module(),
	})
	if err := app.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}

	evBus := forest.MustResolve[*events.Bus](app.Container())
	cmdBus := forest.MustResolve[*cqrs.CommandBus](app.Container())
	queryBus := forest.MustResolve[*cqrs.QueryBus](app.Container())
	sagaBus := forest.MustResolve[*cqrs.SagaBus](app.Container())

	var mwHits atomic.Int32
	cmdBus.Use(func(c context.Context, cmd any, next func(context.Context, any) (any, error)) (any, error) {
		mwHits.Add(1)
		return next(c, cmd)
	})

	var receiptSent atomic.Int32
	cqrs.RegisterCommand(cmdBus, func(_ context.Context, cmd sendReceiptCmd) (bool, error) {
		if cmd.OrderID == "ord_1" {
			receiptSent.Add(1)
		}
		return true, nil
	})
	cqrs.RegisterCommand(cmdBus, func(c context.Context, cmd createOrderCmd) (string, error) {
		agg := &orderAggregate{ID: "ord_1"}
		agg.Record("order.created", orderCreatedEvt{OrderID: agg.ID})
		if err := agg.Commit(c, evBus); err != nil {
			return "", err
		}
		return agg.ID, nil
	})
	cqrs.RegisterQuery(queryBus, func(_ context.Context, q getOrderQuery) (string, error) {
		return "status:paid:" + q.OrderID, nil
	})

	// Reactive saga: order.created -> Execute(sendReceiptCmd)
	cqrs.OnSaga(sagaBus, "order.created", func(c context.Context, evt orderCreatedEvt, cmds *cqrs.CommandBus) error {
		_, err := cqrs.Execute[sendReceiptCmd, bool](c, cmds, sendReceiptCmd{OrderID: evt.OrderID})
		return err
	})

	orderID, err := cqrs.Execute[createOrderCmd, string](ctx, cmdBus, createOrderCmd{Item: "axe"})
	if err != nil || orderID != "ord_1" {
		t.Fatalf("Execute createOrderCmd: id=%q err=%v", orderID, err)
	}
	if receiptSent.Load() != 1 || mwHits.Load() != 2 {
		t.Fatalf("expected saga to trigger receipt (receipts=%d mwHits=%d)", receiptSent.Load(), mwHits.Load())
	}

	status, err := cqrs.Ask[getOrderQuery, string](ctx, queryBus, getOrderQuery{OrderID: orderID})
	if err != nil || status != "status:paid:ord_1" {
		t.Fatalf("Ask getOrderQuery: %q err=%v", status, err)
	}
}
