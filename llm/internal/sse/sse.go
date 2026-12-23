// Package sse implements a minimal Server-Sent Events reader shared by the
// LLM providers.
package sse

import (
	"bufio"
	"context"
	"io"
	"strings"
)

// Event is one dispatched SSE event.
type Event struct {
	Name string // value of the "event:" field, empty if absent
	Data string // "data:" lines joined with "\n"
}

// Read parses SSE events from r and calls fn for each one until r is
// exhausted, ctx is done, or fn returns false. It returns the read error (nil
// on clean EOF or when fn stops the stream).
func Read(ctx context.Context, r io.Reader, fn func(Event) bool) error {
	br := bufio.NewReaderSize(r, 64*1024)
	var name string
	var data []string
	dispatch := func() bool {
		if len(data) == 0 && name == "" {
			return true
		}
		ev := Event{Name: name, Data: strings.Join(data, "\n")}
		name, data = "", nil
		if ev.Data == "" {
			return true
		}
		return fn(ev)
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, err := br.ReadString('\n')
		if len(line) > 0 {
			line = strings.TrimRight(line, "\r\n")
			switch {
			case line == "":
				if !dispatch() {
					return nil
				}
			case strings.HasPrefix(line, ":"):
				// comment / keep-alive
			default:
				field, value, _ := strings.Cut(line, ":")
				value = strings.TrimPrefix(value, " ")
				switch field {
				case "event":
					name = value
				case "data":
					data = append(data, value)
				}
			}
		}
		if err != nil {
			dispatch()
			if err == io.EOF {
				return nil
			}
			return err
		}
	}
}
