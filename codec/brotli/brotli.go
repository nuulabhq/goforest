// Package brotli provides optional HTTP Brotli ("br") response encoding and
// request decoding adapters for Forest using github.com/molecule-man/go-brrr.
package brotli

import (
	"io"

	brrr "github.com/molecule-man/go-brrr"

	"github.com/nuulabhq/goforest"
)

const (
	// EncodingName is the HTTP Content-Encoding token for Brotli (RFC 7932).
	EncodingName = "br"
	// DefaultQuality balances compression ratio and CPU cost for on-the-fly HTTP responses.
	DefaultQuality = 5
	// MinQuality is the fastest Brotli compression level.
	MinQuality = 0
	// MaxQuality is the highest-ratio Brotli compression level.
	MaxQuality = 11
)

// Encoder returns a forest.ResponseEncoder for HTTP "br" output.
// If quality is omitted, DefaultQuality (5) is used; values outside [0, 11] are clamped.
func Encoder(quality ...int) forest.ResponseEncoder {
	q := DefaultQuality
	if len(quality) > 0 {
		q = clampQuality(quality[0])
	}
	return forest.ResponseEncoderFunc{
		Name: EncodingName,
		Writer: func(w io.Writer) (io.WriteCloser, error) {
			return brrr.NewWriter(w, q)
		},
	}
}

// EncoderWithOptions returns a forest.ResponseEncoder for HTTP "br" output with
// explicit brrr.WriterOptions (such as shared dictionaries).
func EncoderWithOptions(quality int, opts brrr.WriterOptions) forest.ResponseEncoder {
	q := clampQuality(quality)
	return forest.ResponseEncoderFunc{
		Name: EncodingName,
		Writer: func(w io.Writer) (io.WriteCloser, error) {
			return brrr.NewWriterOptions(w, q, opts)
		},
	}
}

// Decoder returns a forest.RequestDecoder for HTTP "br" request bodies.
func Decoder(opts ...brrr.ReaderOptions) forest.RequestDecoder {
	var hasOpts bool
	var ro brrr.ReaderOptions
	if len(opts) > 0 {
		hasOpts = true
		ro = opts[0]
	}
	return forest.RequestDecoderFunc{
		Name: EncodingName,
		Reader: func(r io.Reader) (io.ReadCloser, error) {
			if hasOpts {
				br, err := brrr.NewReaderOptions(r, ro)
				if err != nil {
					return nil, err
				}
				return &idempotentReadCloser{rc: br}, nil
			}
			return &idempotentReadCloser{rc: brrr.NewReader(r)}, nil
		},
	}
}

type idempotentReadCloser struct {
	rc     io.ReadCloser
	closed bool
}

func (c *idempotentReadCloser) Read(p []byte) (int, error) {
	return c.rc.Read(p)
}

func (c *idempotentReadCloser) Close() error {
	if c.closed {
		return nil
	}
	c.closed = true
	return c.rc.Close()
}

func clampQuality(q int) int {
	if q < MinQuality {
		return MinQuality
	}
	if q > MaxQuality {
		return MaxQuality
	}
	return q
}
