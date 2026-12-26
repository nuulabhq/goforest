package blueprint

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestShorthand(t *testing.T) {
	d, err := Decode([]byte(`models:
  Customer:
    fields: {name: string, email: string}
    relations: {orders: hasMany(Order), tags: manyToMany(Tag)}
  Tag:
    fields: {name: string}
  Order:
    fields:
      total: decimal(12,2)
      status: enum(pending,paid,shipped)
    relations: {customer: belongsTo(Customer)}
`))
	if err != nil {
		t.Fatal(err)
	}
	order := d.Models["Order"]
	if len(order.ForeignKeys) != 1 || order.Fields["customer_id"].Type != "bigint" || len(order.Fields["status"].Enum) != 3 || len(d.Models["CustomerTag"].ForeignKeys) != 2 {
		t.Fatal(d)
	}
	if !strings.Contains(Mermaid(d), "Customer ||--o{ Order") {
		t.Fatal(Mermaid(d))
	}
	a, _ := json.Marshal(d)
	copy, err := Decode(a)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(copy)
	if string(a) != string(b) {
		t.Fatalf("normalization changed model: %s\n%s", a, b)
	}
	if Snake("APIKey") != "api_key" || ModelName("order_items") != "OrderItem" || !IsSensitive("apiKey") {
		t.Fatal("naming")
	}
}
func TestRejectMalformedAndUnsafe(t *testing.T) {
	for _, input := range []string{
		"models: {X: {fields: {x: string, x: int}}}",
		"models: {X: {fields: {title: {type: string, unknown: 1}}}}",
		"models: {X: {foo: true}}",
		"models: {X: {fields: {x: 'decimal(3,5)'}}}",
		"models: {X: {fields: {x: 'string;DROP'}}}",
		"models: {X: {fields: {'x);DELETE': string}}}",
		"models: {X: {relations: {link: belongsTo(Missing)}}}",
		"models: {X: {relations: {link: manyToMany(X)}}}",
		"models: {X: {fields: {api_key: string}, policy: {read: [public],fields: [api_key]}}}",
		"models: {X: {tenant: tenant_id,fields: {tenant_id: string},policy: {read: [public],fields: [id]}}}",
		"models: {X: {fields: {x: int},policy: {read: [admin],write: [admin],fields: [id,x],writable: [id]}}}",
		"models: {X: {fields: {x: int},policy: {read: [public],write: [public],fields: [x],writable: [x]}}}",
		"models: {X: {fields: &x {id: string}}, Y: {fields: *x}}",
		"models: {X: {}}\n---\nmodels: {Y: {}}",
	} {
		if _, err := Decode([]byte(input)); err == nil {
			t.Errorf("accepted %s", input)
		}
	}
}
func TestKeylessRemainsPrivate(t *testing.T) {
	d, err := Decode([]byte("models: {Log: {table: logs, fields: {message: text}}}"))
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Models["Log"].PrimaryKey) > 0 || len(Lint(d)) < 2 {
		t.Fatal(d)
	}
}

func TestInverseOneToOne(t *testing.T) {
	d, err := Decode([]byte("models: {Avatar: {relations: {user: belongsTo(User)}}, User: {relations: {avatar: hasOne(Avatar)}}}"))
	if err != nil {
		t.Fatal(err)
	}
	if !d.Models["Avatar"].Fields["user_id"].Unique || len(d.Models["User"].Relations) != 1 {
		t.Fatal(d)
	}
}
