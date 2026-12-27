package fastjson

import (
	"encoding/json"
	"testing"
)

type retainingValue struct {
	N    int
	Self *retainingValue
}

func (v *retainingValue) UnmarshalJSON([]byte) error { v.N = 7; v.Self = v; return nil }

func TestSliceCustomDecoderRetainsReceiver(t *testing.T) {
	var dst []struct{ Value retainingValue }
	data := []byte(`[{"Value":{}}]`)
	if !Decode(data, &dst) {
		if err := json.Unmarshal(data, &dst); err != nil {
			t.Fatal(err)
		}
	}
	if got := dst[0].Value.Self; got == nil || got.N != 7 {
		t.Fatalf("cleared decoder receiver: %+v", got)
	}
}

func TestInvalidNumberIsNeverAccepted(t *testing.T) {
	for _, data := range []string{`{"N":"invalid"}`, `{"F":1e999null}`, `{"A":[1e999null]}`, `{"B":1e999null}`} {
		var dst struct {
			N json.Number
			F float64
			A []float64
			B float32
		}
		if Decode([]byte(data), &dst) {
			t.Fatalf("accepted invalid JSON number in %s", data)
		}
	}
}
