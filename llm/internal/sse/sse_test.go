package sse

import (
	"context"
	"strings"
	"testing"
)

func TestRead_MultilineEventsCommentsAndCRLF(t *testing.T) {
	in := ": keep-alive\r\nevent: delta\r\ndata: {\"a\":\r\ndata: 1}\r\n\r\ndata:x\n\ndata: tail"
	var got []Event
	if err := Read(context.Background(), strings.NewReader(in), func(e Event) bool {
		got = append(got, e)
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Name != "delta" || got[0].Data != "{\"a\":\n1}" || got[1].Data != "x" || got[2].Data != "tail" {
		t.Fatalf("got %+v", got)
	}
}
