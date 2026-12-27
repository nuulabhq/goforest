package forest_test

import (
	"errors"
	"math"
	"testing"

	"github.com/nuulabhq/goforest"
)

type rejectedScalar int

func (rejectedScalar) Validate() error { return errors.New("invalid scalar") }

func TestValidateScalarAndSignedZero(t *testing.T) {
	for _, x := range []any{42, "forest", true, [2]int{1, 2}, (*int)(nil)} {
		if err := forest.Validate(x); err != nil {
			t.Errorf("%T: %v", x, err)
		}
	}
	if forest.Validate(rejectedScalar(2)) == nil {
		t.Fatal("custom validation skipped")
	}
	type values struct {
		A float64 `validate:"required"`
		B float32 `validate:"required"`
		C float64 `validate:"required,min=-1"`
	}
	z := math.Copysign(0, -1)
	data := values{z, float32(z), z}
	for _, v := range []any{data, &data} {
		if errs, ok := forest.Validate(v).(forest.ValidationErrors); !ok || len(errs) != 3 {
			t.Fatalf("%T: signed zero passed required: %v", v, errs)
		}
	}
}
