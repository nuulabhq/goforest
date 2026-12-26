package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
)

// importUsage accepts only accounting fields. Do not store prompts, content,
// tool arguments, raw provider logs or a local file path in the trial.
func (m *benchmarkMeasures) importUsage(path string) error {
	info, err := os.Lstat(path)
	const maxBytes = 8 << 20
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxBytes {
		return errors.New("usage requires a regular file up to 8 MiB")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	r := &io.LimitedReader{R: f, N: maxBytes + 1}
	lines := bufio.NewScanner(r)
	var input, output, cached, calls int
	allCached := true
	for lines.Scan() {
		var row struct {
			In    *int `json:"input_tokens"`
			Out   *int `json:"output_tokens"`
			Cache *int `json:"cached_input_tokens"`
		}
		dec := json.NewDecoder(bytes.NewReader(lines.Bytes()))
		dec.DisallowUnknownFields()
		if dec.Decode(&row) != nil || dec.Decode(new(any)) != io.EOF || row.In == nil || row.Out == nil || *row.In < 0 || *row.Out < 0 || *row.In > math.MaxInt-input || *row.Out > math.MaxInt-output {
			return fmt.Errorf("invalid provider usage on line %d", calls+1)
		}
		if row.Cache == nil {
			allCached = false
		} else if *row.Cache < 0 || *row.Cache > *row.In {
			return fmt.Errorf("invalid cache usage on line %d", calls+1)
		} else {
			cached += *row.Cache
		}
		input += *row.In
		output += *row.Out
		calls++
	}
	if lines.Err() != nil || r.N == 0 || calls == 0 {
		return errors.New("empty, oversized or unreadable provider usage")
	}
	m.InputTokens = &input
	m.OutputTokens = &output
	m.ModelCalls = &calls
	if allCached {
		m.CachedInputTokens = &cached
	}
	return nil
}
