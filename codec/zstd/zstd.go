// Package zstd provides optional HTTP Zstandard ("zstd") response encoding and
// request decoding adapters for Forest using github.com/klauspost/compress/zstd.
package zstd

import (
	"io"

	kzstd "github.com/klauspost/compress/zstd"

	"github.com/nuulabhq/goforest"
)

// EncodingName is the HTTP Content-Encoding token for Zstandard (RFC 8878).
const EncodingName = "zstd"

// Encoder returns a forest.ResponseEncoder for HTTP "zstd" output.
// By default it uses single-goroutine concurrency and SpeedDefault for predictable
// per-request latency and memory; pass zstd.EOption values to override defaults.
func Encoder(opts ...kzstd.EOption) forest.ResponseEncoder {
	base := make([]kzstd.EOption, 0, 2+len(opts))
	base = append(base,
		kzstd.WithEncoderConcurrency(1),
		kzstd.WithEncoderLevel(kzstd.SpeedDefault),
	)
	base = append(base, opts...)
	return forest.ResponseEncoderFunc{
		Name: EncodingName,
		Writer: func(w io.Writer) (io.WriteCloser, error) {
			return kzstd.NewWriter(w, base...)
		},
	}
}

// Decoder returns a forest.RequestDecoder for HTTP "zstd" request bodies.
// The default decoder uses one goroutine and an 8 MiB window cap. Pass
// zstd.DOption values to customize window or memory limits.
func Decoder(opts ...kzstd.DOption) forest.RequestDecoder {
	base := make([]kzstd.DOption, 0, 3+len(opts))
	base = append(base,
		kzstd.WithDecoderConcurrency(1),
		kzstd.WithDecoderLowmem(true),
		// Bound memory independently of the limit on decoded output.
		kzstd.WithDecoderMaxWindow(8<<20),
	)
	base = append(base, opts...)
	return forest.RequestDecoderFunc{
		Name: EncodingName,
		Reader: func(r io.Reader) (io.ReadCloser, error) {
			dec, err := kzstd.NewReader(r, base...)
			if err != nil {
				return nil, err
			}
			return &decoderReadCloser{dec: dec}, nil
		},
	}
}

type decoderReadCloser struct {
	dec    *kzstd.Decoder
	closed bool
}

func (d *decoderReadCloser) Read(p []byte) (int, error) {
	return d.dec.Read(p)
}

func (d *decoderReadCloser) Close() error {
	if d.closed {
		return nil
	}
	d.closed = true
	d.dec.Close()
	return nil
}
