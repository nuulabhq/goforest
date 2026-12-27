package forest_test

import (
	"errors"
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
