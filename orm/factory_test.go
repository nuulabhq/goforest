package orm_test

import (
	"fmt"
	"testing"

	"github.com/nuulabhq/goforest/orm"
)

func TestORMModelFactoryMakeStateAndCreateMany(t *testing.T) {
	mock := &p8MockExec{}
	eng := orm.New(mock, orm.PostgresDialect{})
	repo := orm.NewRepository[KnowledgeDoc](eng)

	factory := orm.NewFactory(repo, func(seq int) KnowledgeDoc {
		return KnowledgeDoc{
			TenantID: "t_default",
			Title:    fmt.Sprintf("Doc #%d", seq),
			Active:   true,
		}
	})

	// 1. MakeMany with chained State + StateSeq
	inMem := factory.
		State(func(d *KnowledgeDoc) { d.TenantID = "t_pro" }).
		StateSeq(func(d *KnowledgeDoc, seq int) { d.Title = fmt.Sprintf("Pro-%d", seq) }).
		MakeMany(3)

	if len(inMem) != 3 || inMem[0].TenantID != "t_pro" || inMem[0].Title != "Pro-1" || inMem[2].Title != "Pro-3" {
		t.Fatalf("unexpected MakeMany output: %+v", inMem)
	}

	// 2. CreateMany persists via repository
	created, err := factory.CreateMany(t.Context(), 2, func(d *KnowledgeDoc) {
		d.Active = false
	})
	if err != nil || len(created) != 2 || created[0].Active != false || created[1].Title != "Doc #5" {
		t.Fatalf("CreateMany failed: err=%v items=%+v", err, created)
	}
	if len(mock.queries) != 2 {
		t.Fatalf("expected 2 INSERT queries, got %d", len(mock.queries))
	}
}
