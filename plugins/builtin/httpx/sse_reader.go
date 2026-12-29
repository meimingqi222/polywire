package httpx

import (
	"bytes"
	"errors"
	"io"

	"github.com/meimingqi222/polywire/proto/wire"
	"github.com/meimingqi222/polywire/proto/wire/sse"
)

// WrapSSEStream wraps an upstream SSE io.ReadCloser with a synchronous, goroutine-free
// wire.StreamFrameTransformer so every Read() yields transformed SSE bytes directly.
func WrapSSEStream(src io.ReadCloser, tx wire.StreamFrameTransformer) io.ReadCloser {
	if src == nil || tx == nil {
		return src
	}
	return &sseTransformReadCloser{
		src:    src,
		tx:     tx,
		parser: sse.NewParser(),
		tmp:    make([]byte, 8192),
	}
}

type sseTransformReadCloser struct {
	src     io.ReadCloser
	tx      wire.StreamFrameTransformer
	parser  *sse.Parser
	out     bytes.Buffer
	tmp     []byte
	eof     bool
	flushed bool
}

func (r *sseTransformReadCloser) Read(p []byte) (int, error) {
	for r.out.Len() == 0 {
		if r.eof {
			if r.flushed {
				return 0, io.EOF
			}
			r.flushed = true
			for _, f := range r.parser.Flush() {
				outFrames, err := r.tx.Transform(f)
				if err != nil {
					return 0, err
				}
				for _, of := range outFrames {
					_ = sse.FormatFrame(&r.out, of)
				}
			}
			tail, err := r.tx.Flush()
			if err != nil {
				return 0, err
			}
			for _, of := range tail {
				_ = sse.FormatFrame(&r.out, of)
			}
			if r.out.Len() == 0 {
				return 0, io.EOF
			}
			break
		}

		n, rerr := r.src.Read(r.tmp)
		if n > 0 {
			for _, f := range r.parser.Feed(r.tmp[:n]) {
				outFrames, err := r.tx.Transform(f)
				if err != nil {
					return 0, err
				}
				for _, of := range outFrames {
					_ = sse.FormatFrame(&r.out, of)
				}
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				r.eof = true
				continue
			}
			return 0, rerr
		}
	}
	return r.out.Read(p)
}

func (r *sseTransformReadCloser) Close() error {
	return r.src.Close()
}
