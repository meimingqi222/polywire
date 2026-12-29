package responses

import (
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

type customInputPhase uint8

const (
	customPhaseHeader customInputPhase = iota
	customPhaseText
	customPhaseEscape
	customPhaseUnicode
	customPhaseDone
	customPhaseInvalid
)

// CustomToolInputDecoder incrementally extracts the unescaped string value of
// a single JSON string field (default `{"input":"..."}`) across arbitrary chunk
// boundaries, withholding incomplete escape sequences and UTF-16 surrogate pairs
// until they resolve. Synchronous and goroutine-free.
type CustomToolInputDecoder struct {
	header            string
	whitespaceOffsets [4]int
	phase             customInputPhase
	headerOffset      int
	unicodeBuf        [4]byte
	unicodeLen        int
	highSurrogate     rune
	value             strings.Builder
}

// NewCustomToolInputDecoder creates a streaming decoder for `{"<field>":"..."}`.
// If field is empty, it defaults to "input".
func NewCustomToolInputDecoder(field string) *CustomToolInputDecoder {
	if field == "" {
		field = "input"
	}
	return &CustomToolInputDecoder{
		header: `{"` + field + `":"`,
		// JSON allows whitespace before `{`, before key `"`, before `:`, and before value `"`.
		whitespaceOffsets: [4]int{0, 1, 3 + len(field), 4 + len(field)},
		phase:             customPhaseHeader,
	}
}

// Value returns all decoded free-form text emitted so far.
func (d *CustomToolInputDecoder) Value() string {
	return d.value.String()
}

// Push feeds the next raw JSON argument chunk and returns any newly decoded
// free-form text along with ok=true once inside the string value. Returns
// ("", false) while still reading the header or if the stream is invalid.
func (d *CustomToolInputDecoder) Push(delta string) (string, bool) {
	if d.phase == customPhaseInvalid {
		return "", false
	}
	if d.phase == customPhaseDone {
		return "", true
	}

	var frag strings.Builder
	flushPendingHigh := func() {
		if d.highSurrogate != 0 {
			frag.WriteRune(utf8.RuneError)
			d.highSurrogate = 0
		}
	}

	for i := 0; i < len(delta); {
		switch d.phase {
		case customPhaseHeader:
			d.readHeader(delta[i])
			i++

		case customPhaseText:
			start := i
			for i < len(delta) {
				b := delta[i]
				if b == '"' || b == '\\' || b < 0x20 {
					break
				}
				i++
			}
			if i > start {
				flushPendingHigh()
				frag.WriteString(delta[start:i])
			}
			if i >= len(delta) {
				break
			}
			b := delta[i]
			i++
			switch {
			case b == '"':
				flushPendingHigh()
				d.phase = customPhaseDone
				i = len(delta)
			case b == '\\':
				d.phase = customPhaseEscape
			default:
				// Unescaped ASCII control character (U+0000..U+001F) is invalid in JSON strings.
				d.phase = customPhaseInvalid
			}

		case customPhaseEscape:
			b := delta[i]
			i++
			if b == 'u' {
				d.phase = customPhaseUnicode
				d.unicodeLen = 0
			} else if esc, ok := decodeJSONEscape(b); ok {
				flushPendingHigh()
				frag.WriteByte(esc)
				d.phase = customPhaseText
			} else {
				d.phase = customPhaseInvalid
			}

		case customPhaseUnicode:
			b := delta[i]
			i++
			if !isHexDigit(b) {
				d.phase = customPhaseInvalid
				break
			}
			d.unicodeBuf[d.unicodeLen] = b
			d.unicodeLen++
			if d.unicodeLen == 4 {
				code, err := strconv.ParseUint(string(d.unicodeBuf[:]), 16, 16)
				if err != nil {
					d.phase = customPhaseInvalid
					break
				}
				r := rune(code)
				switch {
				case r >= 0xD800 && r <= 0xDBFF:
					flushPendingHigh()
					d.highSurrogate = r
				case r >= 0xDC00 && r <= 0xDFFF:
					if d.highSurrogate != 0 {
						frag.WriteRune(utf16.DecodeRune(d.highSurrogate, r))
						d.highSurrogate = 0
					} else {
						frag.WriteRune(utf8.RuneError)
					}
				default:
					flushPendingHigh()
					frag.WriteRune(r)
				}
				d.phase = customPhaseText
			}

		case customPhaseDone:
			i = len(delta)
		}

		if d.phase == customPhaseInvalid {
			return "", false
		}
	}

	if d.phase == customPhaseHeader {
		return "", false
	}

	emitted := frag.String()
	if emitted != "" {
		d.value.WriteString(emitted)
	}
	return emitted, true
}

func (d *CustomToolInputDecoder) readHeader(b byte) {
	if d.allowsWhitespace(d.headerOffset) && isJSONWhitespace(b) {
		return
	}
	if b != d.header[d.headerOffset] {
		d.phase = customPhaseInvalid
		return
	}
	d.headerOffset++
	if d.headerOffset == len(d.header) {
		d.phase = customPhaseText
	}
}

func (d *CustomToolInputDecoder) allowsWhitespace(offset int) bool {
	for _, allowed := range d.whitespaceOffsets {
		if offset == allowed {
			return true
		}
	}
	return false
}

func isJSONWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

func isHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func decodeJSONEscape(b byte) (byte, bool) {
	switch b {
	case '"':
		return '"', true
	case '\\':
		return '\\', true
	case '/':
		return '/', true
	case 'b':
		return '\b', true
	case 'f':
		return '\f', true
	case 'n':
		return '\n', true
	case 'r':
		return '\r', true
	case 't':
		return '\t', true
	default:
		return 0, false
	}
}
