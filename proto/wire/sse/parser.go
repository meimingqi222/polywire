package sse

import (
	"bytes"
	"io"

	"github.com/meimingqi222/polywire/proto/wire"
)

// Parser is a streaming, goroutine-free Server-Sent Events parser.
// Feed arbitrary byte chunks (from an HTTP body or buffer) and receive complete frames.
type Parser struct {
	buf       []byte
	eventName string
	eventID   string
	dataLines [][]byte
}

// NewParser creates a fresh SSE Parser.
func NewParser() *Parser {
	return &Parser{}
}

// Feed appends chunk and returns all complete SSE frames delimited by blank lines.
func (p *Parser) Feed(chunk []byte) []wire.SSEFrame {
	if len(chunk) > 0 {
		p.buf = append(p.buf, chunk...)
	}
	var frames []wire.SSEFrame
	for {
		nl := bytes.IndexByte(p.buf, '\n')
		if nl < 0 {
			break
		}
		line := p.buf[:nl]
		p.buf = p.buf[nl+1:]
		if len(line) > 0 && line[len(line)-1] == '\r' {
			line = line[:len(line)-1]
		}
		if frame, ok := p.consumeLine(line); ok {
			frames = append(frames, frame)
		}
	}
	// Compact buffer when empty so large transient chunks don't stay pinned.
	if len(p.buf) == 0 && cap(p.buf) > 64*1024 {
		p.buf = nil
	}
	return frames
}

// Flush processes any trailing unterminated line and flushes any pending buffered event.
func (p *Parser) Flush() []wire.SSEFrame {
	var frames []wire.SSEFrame
	if len(p.buf) > 0 {
		line := p.buf
		p.buf = nil
		if len(line) > 0 && line[len(line)-1] == '\r' {
			line = line[:len(line)-1]
		}
		if frame, ok := p.consumeLine(line); ok {
			frames = append(frames, frame)
		}
	}
	if frame, ok := p.dispatch(); ok {
		frames = append(frames, frame)
	}
	return frames
}

func (p *Parser) consumeLine(line []byte) (wire.SSEFrame, bool) {
	if len(line) == 0 {
		return p.dispatch()
	}
	if line[0] == ':' {
		// Comment / heartbeat line
		return wire.SSEFrame{}, false
	}
	var field, value []byte
	if colon := bytes.IndexByte(line, ':'); colon >= 0 {
		field = line[:colon]
		value = line[colon+1:]
		if len(value) > 0 && value[0] == ' ' {
			value = value[1:]
		}
	} else {
		field = line
	}

	switch string(field) {
	case "event":
		p.eventName = string(value)
	case "id":
		if bytes.IndexByte(value, 0) < 0 {
			p.eventID = string(value)
		}
	case "data":
		cp := make([]byte, len(value))
		copy(cp, value)
		p.dataLines = append(p.dataLines, cp)
	}
	return wire.SSEFrame{}, false
}

func (p *Parser) dispatch() (wire.SSEFrame, bool) {
	if len(p.dataLines) == 0 && p.eventName == "" && p.eventID == "" {
		return wire.SSEFrame{}, false
	}
	var data []byte
	if len(p.dataLines) == 1 {
		data = p.dataLines[0]
	} else if len(p.dataLines) > 1 {
		data = bytes.Join(p.dataLines, []byte("\n"))
	}
	frame := wire.SSEFrame{
		Event: p.eventName,
		Data:  data,
		ID:    p.eventID,
	}
	p.eventName = ""
	p.eventID = ""
	p.dataLines = p.dataLines[:0]
	return frame, true
}

// FormatFrame writes an SSEFrame in canonical wire format to dst.
func FormatFrame(dst io.Writer, frame wire.SSEFrame) error {
	var buf bytes.Buffer
	if frame.ID != "" {
		buf.WriteString("id: ")
		buf.WriteString(frame.ID)
		buf.WriteByte('\n')
	}
	if frame.Event != "" {
		buf.WriteString("event: ")
		buf.WriteString(frame.Event)
		buf.WriteByte('\n')
	}
	if len(frame.Data) > 0 {
		lines := bytes.Split(frame.Data, []byte("\n"))
		for _, line := range lines {
			buf.WriteString("data: ")
			buf.Write(line)
			buf.WriteByte('\n')
		}
	} else {
		buf.WriteString("data: \n")
	}
	buf.WriteByte('\n')
	_, err := dst.Write(buf.Bytes())
	return err
}
