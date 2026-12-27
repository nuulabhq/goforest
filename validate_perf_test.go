package forest_test

import (
	"errors"
	"math"
	"net/mail"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/nuulabhq/goforest"
)

type validatedOrder struct {
	SKU      string `json:"sku" validate:"required,pattern=^[a-z]+$"`
	Quantity int    `json:"quantity" validate:"required, gte=1, max=1000"`
}

func TestValidateNestedFields(t *testing.T) {
	type Address struct {
		Street string `json:"street,omitempty" validate:"required"`
	}
	type Basket struct {
		*Address
		Next  *Basket            `json:"next"`
		Items *[]*validatedOrder `json:"items" validate:"-"`
		Tags  []string           `json:"tags" validate:"max=1"`
	}
	items := []*validatedOrder{nil, {SKU: "1", Quantity: -1}, {}}
	in := Basket{Next: &Basket{Address: &Address{}, Items: &items, Tags: []string{"x", "y"}}}
	want := forest.ValidationErrors{
		{Field: "next.street", Rule: "required", Message: "next.street is required"},
		{Field: "next.items[1].sku", Rule: "pattern", Message: "next.items[1].sku does not match required pattern"},
		{Field: "next.items[1].quantity", Rule: "gte", Message: "next.items[1].quantity must satisfy gte 1"},
		{Field: "next.items[2].sku", Rule: "required", Message: "next.items[2].sku is required"},
		{Field: "next.items[2].quantity", Rule: "required", Message: "next.items[2].quantity is required"},
		{Field: "next.tags", Rule: "max", Message: "next.tags must have at most 1 items"},
	}
	var got forest.ValidationErrors
	if err := forest.Validate(&in); !errors.As(err, &got) || !slices.Equal(got, want) {
		t.Fatalf("validation errors: %#v", err)
	}
}

type customOnly struct{ Code string }

func (r *customOnly) Validate() error {
	if r.Code == "" {
		return errors.New("missing code")
	}
	return nil
}

func TestValidateUntaggedCustom(t *testing.T) {
	r := &customOnly{Code: "hello"}
	if err := forest.Validate(r); err != nil {
		t.Fatal(err)
	}
	r.Code = ""
	var got forest.ValidationErrors
	want := forest.ValidationErrors{{Field: "_", Rule: "custom", Message: "missing code"}}
	if err := forest.Validate(r); !errors.As(err, &got) || !slices.Equal(got, want) {
		t.Fatalf("custom validation errors: %#v", err)
	}
}

func TestValidateConcurrentRules(t *testing.T) {
	type request struct {
		Mode string `json:"-" query:"mode" validate:"oneof=read write,pattern=^[a-z]+$"`
		Size int    `header:"Size" validate:"min=invalid, gt=2, lt=6"`
	}
	want := forest.ValidationErrors{
		{Field: "mode", Rule: "oneof", Message: "mode must be one of [read, write]"},
		{Field: "mode", Rule: "pattern", Message: "mode does not match required pattern"},
		{Field: "Size", Rule: "lt", Message: "Size must satisfy lt 6"},
	}
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			if err := forest.Validate(request{Mode: "read", Size: 3}); err != nil {
				t.Error(err)
			}
			var got forest.ValidationErrors
			if err := forest.Validate(request{Mode: "?", Size: 6}); !errors.As(err, &got) || !slices.Equal(got, want) {
				t.Errorf("validation errors: %#v", err)
			}
		})
	}
	wg.Wait()
}

func BenchmarkValidate(b *testing.B) {
	type order struct {
		SKU      string `json:"sku"`
		Quantity int    `json:"quantity"`
	}
	type tagged struct {
		SKU      string `json:"sku" validate:"required,min=1"`
		Quantity int    `json:"quantity" validate:"required,min=1,max=1000"`
	}
	for _, tc := range []struct {
		name  string
		input any
	}{
		{"Untagged", &order{SKU: "cedar", Quantity: 3}},
		{"Tagged", &tagged{SKU: "cedar", Quantity: 3}},
		{"Pattern", &validatedOrder{SKU: "cedar", Quantity: 3}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if err := forest.Validate(tc.input); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestValidateLengthsAndEmail(t *testing.T) {
	type input struct {
		Min   string `json:"min" validate:"min=3"`
		Max   string `json:"max" validate:"max=3"`
		Email string `json:"email" validate:"email"`
	}
	// Lengths count characters, even where the byte length would mislead.
	for _, text := range []string{"a", "ab", "abc", "abcd", "é", "éé", "ééé", "éééé", "🌲🌲🌲", "🌲🌲🌲🌲", "\xff\xff\xff\xff", strings.Repeat("🌲", 9)} {
		n := utf8.RuneCountInString(text)
		var got forest.ValidationErrors
		errors.As(forest.Validate(input{Min: text, Max: text}), &got)
		short, long := false, false
		for _, e := range got {
			short, long = short || e.Rule == "min", long || e.Rule == "max"
		}
		if short != (n < 3) || long != (n > 3) {
			t.Errorf("%q has %d characters: %v", text, n, got)
		}
	}
	for _, email := range []string{"a@b.co", "first.last+tag@sub-domain.example.com", "a_b@x.io", "a@b", "a@b.", "a@.b", ".a@b.c", "a.@b.c",
		"a..b@c.d", "a@b..c", "@b.c", "a@", "a", "a b@c.d", "a@b@c.d", "Name <a@b.co>", "\"q q\"@b.co", "é@b.co", "a@b_c.d", "a@-b.c"} {
		addr, err := mail.ParseAddress(email)
		valid := err == nil && strings.Contains(addr.Address[strings.Index(addr.Address, "@"):], ".")
		if got := forest.Validate(input{Min: "abc", Email: email}) == nil; got != valid {
			t.Errorf("%q accepted: %t, net/mail: %t", email, got, valid)
		}
	}
}

func BenchmarkValidateCollection(b *testing.B) {
	type item struct {
		SKU      string  `validate:"required,min=3,max=32"`
		Quantity int     `validate:"required,min=1,max=1000"`
		Price    float64 `validate:"required,gt=0"`
	}
	input := struct {
		Items []item `validate:"required,min=1,max=100"`
	}{Items: make([]item, 20)}
	for i := range input.Items {
		input.Items[i] = item{"cedar", i + 1, 3.5}
	}
	b.ReportAllocs()
	for b.Loop() {
		if err := forest.Validate(&input); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkValidateNestedOrder(b *testing.B) {
	type customer struct {
		Name  string `json:"name" validate:"required,min=2,max=100"`
		Email string `json:"email" validate:"required,email"`
	}
	type address struct {
		Line1      string `json:"line1" validate:"required,max=200"`
		City       string `json:"city" validate:"required,max=100"`
		PostalCode string `json:"postal_code" validate:"required,min=3,max=12"`
		Country    string `json:"country" validate:"required,oneof=US CA GB DE"`
	}
	type line struct {
		SKU      string  `json:"sku" validate:"required,min=3,max=32"`
		Quantity int     `json:"quantity" validate:"required,min=1,max=1000"`
		Price    float64 `json:"price" validate:"required,gt=0"`
	}
	type order struct {
		Customer customer `json:"customer"`
		Address  address  `json:"address"`
		Items    []line   `json:"items" validate:"required,min=1,max=100"`
		Note     string   `json:"note" validate:"max=500"`
	}
	in := order{
		Customer: customer{Name: "Pine Lumber", Email: "orders@example.com"},
		Address:  address{Line1: "12 Forest Road", City: "Portland", PostalCode: "97201", Country: "US"},
		Items:    make([]line, 20),
		Note:     "Leave at the loading dock",
	}
	for i := range in.Items {
		in.Items[i] = line{SKU: "SKU-0001", Quantity: i%5 + 1, Price: float64(i+10) + 0.25}
	}
	b.ReportAllocs()
	for b.Loop() {
		if err := forest.Validate(&in); err != nil {
			b.Fatal(err)
		}
	}
}

type namedCode string

func (n namedCode) String() string { return "CODE:" + string(n) }

func TestValidateFastPathSemantics(t *testing.T) {
	type nestedItem struct {
		SKU      string  `json:"sku" validate:"required,min=3,max=8"`
		Quantity int     `json:"quantity" validate:"required,min=1,max=100"`
		Price    float64 `json:"price" validate:"required,gt=0,lte=999.5"`
	}
	type payload struct {
		Email   string       `json:"email" validate:"required,email"`
		Site    string       `json:"site" validate:"url"`
		ID      string       `json:"id" validate:"uuid"`
		Alpha   string       `json:"alpha" validate:"alpha"`
		Alnum   string       `json:"alnum" validate:"alphanum"`
		Country string       `json:"country" validate:"required,oneof=US CA GB DE"`
		Code    namedCode    `json:"code" validate:"oneof=CODE:ok"`
		Note    string       `json:"note" validate:"max=5"`
		Items   []nestedItem `json:"items" validate:"required,min=1,max=3"`
	}

	valid := payload{
		Email:   "orders@example.com",
		Site:    "https://example.com/path",
		ID:      "6f1c2a9e-3b7d-4c55-9a10-2f8e6d4b7c31",
		Alpha:   "Cedar",
		Alnum:   "Cedar42",
		Country: "US",
		Code:    "ok",
		Note:    "   \u00a0 ", // Unicode blank is treated as empty optional
		Items:   []nestedItem{{SKU: "ééé", Quantity: 1, Price: 0.01}},
	}
	if err := forest.Validate(&valid); err != nil {
		t.Fatalf("expected valid payload, got %v", err)
	}
	if err := forest.Validate(valid); err != nil {
		t.Fatalf("expected valid value payload, got %v", err)
	}

	// Verify pointer fast path and value slow path agree on edge failures.
	cases := []struct {
		name   string
		mutate func(*payload)
		field  string
		rule   string
	}{
		{"blank_unicode_required", func(p *payload) { p.Items[0].SKU = "\u00a0" }, "items[0].sku", "required"},
		{"short_multibyte", func(p *payload) { p.Items[0].SKU = "éé" }, "items[0].sku", "min"},
		{"long_ascii", func(p *payload) { p.Items[0].SKU = "123456789" }, "items[0].sku", "max"},
		{"price_zero", func(p *payload) { p.Items[0].Price = 0 }, "items[0].price", "required"},
		{"price_nan_gt", func(p *payload) { p.Items[0].Price = math.NaN() }, "items[0].price", "gt"},
		{"price_gt_fail", func(p *payload) { p.Items[0].Price = -1 }, "items[0].price", "gt"},
		{"price_lte_fail", func(p *payload) { p.Items[0].Price = 999.6 }, "items[0].price", "lte"},
		{"bad_uuid", func(p *payload) { p.ID = "6f1c2a9e-3b7d-4c55-9a10-2f8e6d4b7c3g" }, "id", "uuid"},
		{"bad_oneof", func(p *payload) { p.Country = "FR" }, "country", "oneof"},
		{"bad_named_oneof", func(p *payload) { p.Code = "nope" }, "code", "oneof"},
		{"bad_alpha", func(p *payload) { p.Alpha = "abc1" }, "alpha", "alpha"},
		{"bad_alnum", func(p *payload) { p.Alnum = "abc-1" }, "alnum", "alphanum"},
		{"bad_url", func(p *payload) { p.Site = "not a url" }, "site", "url"},
		{"too_many_items", func(p *payload) {
			p.Items = append(p.Items, p.Items[0], p.Items[0], p.Items[0])
		}, "items", "max"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := valid
			p.Items = slices.Clone(valid.Items)
			tc.mutate(&p)
			errPtr := forest.Validate(&p)
			errVal := forest.Validate(p)
			var gotPtr, gotVal forest.ValidationErrors
			if !errors.As(errPtr, &gotPtr) || !errors.As(errVal, &gotVal) || !slices.Equal(gotPtr, gotVal) {
				t.Fatalf("pointer vs value mismatch:\n ptr=%#v\n val=%#v", errPtr, errVal)
			}
			if len(gotPtr) == 0 || gotPtr[0].Field != tc.field || gotPtr[0].Rule != tc.rule {
				t.Fatalf("got %#v, want field=%s rule=%s", gotPtr, tc.field, tc.rule)
			}
		})
	}
}
