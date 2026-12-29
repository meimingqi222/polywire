package claude

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math/bits"
)

const (
	ClaudeCodeVersion          = "2.1.220"
	BillingHeaderPrefix        = "x-anthropic-billing-header:"
	CchSeed             uint64 = 0x4d659218e32a3268
	CchPlaceholderStr          = "cch=00000"
	cchSearchWindow            = 150
)

var (
	cchPlaceholderBytes = []byte(CchPlaceholderStr)
	billingSystemMarker = []byte(`"system":[{"type":"text","text":"` + BillingHeaderPrefix)
)

// CreateClaudeBillingHeader constructs the `x-anthropic-billing-header` text with `cch=00000`
// placeholder, matching copilot-api/src/services/claude/cch.ts bit-for-bit.
func CreateClaudeBillingHeader(firstUserMessageText string) string {
	// JS string indexing operates on UTF-16 code units; for ASCII/BMP characters runes match,
	// and we index UTF-16 units cleanly for full parity.
	u16 := encodeUTF16(firstUserMessageText)
	pick := func(idx int) string {
		if idx < len(u16) {
			return string(rune(u16[idx]))
		}
		return "0"
	}
	k := pick(4) + pick(7) + pick(20)
	sum := sha256.Sum256([]byte("59cf53e54c78" + k + ClaudeCodeVersion))
	versionSuffix := hex.EncodeToString(sum[:])[:3]
	return fmt.Sprintf("%s cc_version=%s.%s; cc_entrypoint=claude-desktop; %s;",
		BillingHeaderPrefix, ClaudeCodeVersion, versionSuffix, CchPlaceholderStr)
}

func encodeUTF16(s string) []uint16 {
	var out []uint16
	for _, r := range s {
		if r <= 0xFFFF {
			out = append(out, uint16(r))
		} else {
			r -= 0x10000
			out = append(out, uint16(0xD800+(r>>10)), uint16(0xDC00+(r&0x3FF)))
		}
	}
	return out
}

// PatchCchResult reports the outcome of PatchCch.
type PatchCchResult string

const (
	PatchCchPatched         PatchCchResult = "patched"
	PatchCchNoBillingHeader PatchCchResult = "no-billing-header"
	PatchCchUnanchored      PatchCchResult = "unanchored"
)

// PatchCch computes XXHash64(body_with_placeholder, CchSeed) & 0xfffff (5 lowercase hex chars)
// and overwrites the `cch=00000` digits in place inside body.
func PatchCch(body []byte) PatchCchResult {
	markerIdx := bytes.Index(body, billingSystemMarker)
	if markerIdx == -1 {
		return PatchCchNoBillingHeader
	}
	searchFrom := markerIdx + len(billingSystemMarker)
	rel := bytes.Index(body[searchFrom:], cchPlaceholderBytes)
	if rel == -1 || rel > cchSearchWindow {
		return PatchCchUnanchored
	}
	idx := searchFrom + rel

	h := XXHash64(body, CchSeed)
	cch := fmt.Sprintf("%05x", h&0xfffff)
	copy(body[idx+4:idx+9], cch)
	return PatchCchPatched
}

// Pure-Go standard XXHash64 implementation (zero external dependencies) matching
// Bun.hash.xxHash64(data, seed) bit-for-bit across all lengths and seeds.
const (
	xxPrime1 uint64 = 11400714785074694791
	xxPrime2 uint64 = 14029467366897019727
	xxPrime3 uint64 = 1609587929392839161
	xxPrime4 uint64 = 9650029242287828579
	xxPrime5 uint64 = 2870177450012600261
)

func XXHash64(b []byte, seed uint64) uint64 {
	n := len(b)
	var h uint64
	i := 0

	if n >= 32 {
		v1 := seed + xxPrime1 + xxPrime2
		v2 := seed + xxPrime2
		v3 := seed
		v4 := seed - xxPrime1
		limit := n - 32
		for i <= limit {
			v1 = xxRound(v1, binary.LittleEndian.Uint64(b[i:]))
			v2 = xxRound(v2, binary.LittleEndian.Uint64(b[i+8:]))
			v3 = xxRound(v3, binary.LittleEndian.Uint64(b[i+16:]))
			v4 = xxRound(v4, binary.LittleEndian.Uint64(b[i+24:]))
			i += 32
		}
		h = bits.RotateLeft64(v1, 1) + bits.RotateLeft64(v2, 7) + bits.RotateLeft64(v3, 12) + bits.RotateLeft64(v4, 18)
		h = xxMergeRound(h, v1)
		h = xxMergeRound(h, v2)
		h = xxMergeRound(h, v3)
		h = xxMergeRound(h, v4)
	} else {
		h = seed + xxPrime5
	}

	h += uint64(n)

	for i+8 <= n {
		k1 := xxRound(0, binary.LittleEndian.Uint64(b[i:]))
		h ^= k1
		h = bits.RotateLeft64(h, 27)*xxPrime1 + xxPrime4
		i += 8
	}
	if i+4 <= n {
		h ^= uint64(binary.LittleEndian.Uint32(b[i:])) * xxPrime1
		h = bits.RotateLeft64(h, 23)*xxPrime2 + xxPrime3
		i += 4
	}
	for i < n {
		h ^= uint64(b[i]) * xxPrime5
		h = bits.RotateLeft64(h, 11) * xxPrime1
		i++
	}

	h ^= h >> 33
	h *= xxPrime2
	h ^= h >> 29
	h *= xxPrime3
	h ^= h >> 32
	return h
}

func xxRound(acc, input uint64) uint64 {
	acc += input * xxPrime2
	acc = bits.RotateLeft64(acc, 31)
	return acc * xxPrime1
}

func xxMergeRound(acc, val uint64) uint64 {
	val = xxRound(0, val)
	acc ^= val
	return acc*xxPrime1 + xxPrime4
}
