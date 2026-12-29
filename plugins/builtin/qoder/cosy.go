package qoder

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/meimingqi222/polywire/plugins/builtin/httpx"
)

const (
	CosyVersion = "1.1.85"

	GlobalAPIHost     = "https://api3.qoder.sh"
	GlobalOpenAPIHost = "https://openapi.qoder.sh"
	CNAPIHost         = "https://gateway.qoder.com.cn"
	CNOpenAPIHost     = "https://openapi.qoder.com.cn"

	ChatPath       = "/algo/api/v2/service/pro/sse/agent_chat_generation?FetchKeys=llm_model_result&AgentId=agent_common&Encode=1"
	ListModelsPath = "/algo/api/v2/model/list?Encode=1"

	// Custom 64-char base64 alphabet dumped from Qoder client (63 -> '!', pad -> '$').
	BodyAlphabet = "_doRTgHZBKcGVjlvpC,@aFSx#DPuNJme&i*MzLOEn)sUrthbf%Y^w.(kIQyXqWA!"
)

var alphabetDecode [256]int8

func init() {
	for i := range alphabetDecode {
		alphabetDecode[i] = -1
	}
	for i := 0; i < len(BodyAlphabet); i++ {
		alphabetDecode[BodyAlphabet[i]] = int8(i)
	}
}

// BodyEncode encodes data using Qoder's custom MSB-first 64-char alphabet padded with '$' to 4-char groups.
func BodyEncode(data []byte) string {
	chars := (len(data)*8 + 5) / 6
	paddedLen := ((chars + 3) / 4) * 4
	out := make([]byte, paddedLen)
	n := 0
	acc := 0
	nb := 0
	for _, b := range data {
		acc = ((acc << 8) | int(b)) & 0xffffff
		nb += 8
		for nb >= 6 {
			nb -= 6
			out[n] = BodyAlphabet[(acc>>nb)&0x3f]
			n++
		}
	}
	if nb > 0 {
		out[n] = BodyAlphabet[(acc<<(6-nb))&0x3f]
		n++
	}
	for n < paddedLen {
		out[n] = '$'
		n++
	}
	return string(out)
}

// BodyDecode reverses BodyEncode.
func BodyDecode(s string) []byte {
	var out []byte
	for gi := 0; gi+4 <= len(s); gi += 4 {
		var vals [4]int
		nv := 0
		for i := 0; i < 4; i++ {
			ch := s[gi+i]
			if ch == '$' {
				continue
			}
			vals[nv] = int(alphabetDecode[ch])
			nv++
		}
		if nv == 0 {
			continue
		}
		x := 0
		for i := 0; i < nv; i++ {
			x = (x << 6) | vals[i]
		}
		nb := (6 * nv) / 8
		for k := 0; k < nb; k++ {
			sh := 6*nv - 8*(k+1)
			out = append(out, byte((x>>sh)&0xff))
		}
	}
	return out
}

func swapOuterThirds(s string) string {
	third := len(s) / 3
	if third == 0 {
		return s
	}
	return s[len(s)-third:] + s[third:len(s)-third] + s[:third]
}

// EncodeRequestBody produces the wire body expected by Qoder's Encode=1 endpoints:
// custom base64 followed by swapping the outer thirds.
func EncodeRequestBody(plaintext []byte) string {
	return swapOuterThirds(BodyEncode(plaintext))
}

// DecodeRequestBody reverses EncodeRequestBody.
func DecodeRequestBody(wire string) []byte {
	return BodyDecode(swapOuterThirds(wire))
}

// Embedded 1024-bit RSA public key used to wrap the per-request AES-128-CBC key in COSY headers.
const qoderRSAPublicKeyPEM = `-----BEGIN PUBLIC KEY-----
MIGfMA0GCSqGSIb3DQEBAQUAA4GNADCBiQKBgQDA8iMH5c02LilrsERw9t6Pv5Nc
4k6Pz1EaDicBMpdpxKduSZu5OANqUq8er4GM95omAGIOPOh+Nx0spthYA2BqGz+l
6HRkPJ7S236FZz73In/KVuLnwI8JJ2CbuJap8kvheCCZpmAWpb/cPx/3Vr/J6I17
XcW+ML9FoCI6AOvOzwIDAQAB
-----END PUBLIC KEY-----`

var parsedRSAPubKey *rsa.PublicKey

func getRSAPubKey() (*rsa.PublicKey, error) {
	if parsedRSAPubKey != nil {
		return parsedRSAPubKey, nil
	}
	blk, _ := pem.Decode([]byte(qoderRSAPublicKeyPEM))
	if blk == nil {
		return nil, errors.New("qoder: failed to decode RSA public key PEM")
	}
	pubAny, err := x509.ParsePKIXPublicKey(blk.Bytes)
	if err != nil {
		return nil, err
	}
	pub, ok := pubAny.(*rsa.PublicKey)
	if !ok {
		return nil, errors.New("qoder: parsed key is not RSA")
	}
	parsedRSAPubKey = pub
	return pub, nil
}

// QoderUser identifies the signed account for COSY request authentication.
type QoderUser struct {
	UID       string
	Name      string
	Email     string
	Token     string
	MachineID string
}

func pkcs7Pad(src []byte, blockSize int) []byte {
	pad := blockSize - (len(src) % blockSize)
	out := make([]byte, len(src)+pad)
	copy(out, src)
	for i := len(src); i < len(out); i++ {
		out[i] = byte(pad)
	}
	return out
}

// AES128CBCEncrypt encrypts plaintext with AES-128-CBC + PKCS#7 padding.
func AES128CBCEncrypt(key, iv, plaintext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	padded := pkcs7Pad(plaintext, aes.BlockSize)
	out := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, padded)
	return out, nil
}

// CosySignature computes Qoder's 5-part MD5 hex signature.
func CosySignature(payload, keyB64 string, ts int64, wireBody, signPath string) string {
	msg := fmt.Sprintf("%s\n%s\n%d\n%s\n%s", payload, keyB64, ts, wireBody, signPath)
	sum := md5.Sum([]byte(msg))
	return hex.EncodeToString(sum[:])
}

// SignPath strips any leading "/algo" prefix and query string from rawURL.
func SignPath(rawURL string) string {
	u, err := url.Parse(rawURL)
	path := strings.TrimSpace(rawURL)
	if err == nil && u.Path != "" {
		path = u.Path
	}
	return strings.TrimPrefix(path, "/algo")
}

func machineOS() string {
	arch := runtime.GOARCH
	switch arch {
	case "amd64":
		arch = "x86_64"
	case "386":
		arch = "x86"
	case "arm64":
		arch = "aarch64"
	}
	osName := runtime.GOOS
	if osName == "windows" {
		osName = "win32"
	}
	return arch + "_" + osName
}

// BuildCosyHeaders builds the complete signed COSY header set for one Qoder /algo request.
func BuildCosyHeaders(rawURL string, user QoderUser, wireBody string, ts int64) (map[string]string, error) {
	if user.MachineID == "" {
		return nil, errors.New("qoder: missing account machineId")
	}
	pub, err := getRSAPubKey()
	if err != nil {
		return nil, err
	}
	blobJSON, err := json.Marshal(map[string]string{
		"uid":                  user.UID,
		"aid":                  "",
		"name":                 user.Name,
		"email":                user.Email,
		"security_oauth_token": user.Token,
	})
	if err != nil {
		return nil, err
	}
	aesKey := []byte(strings.ReplaceAll(httpx.NewUUIDv4(), "-", "")[:16])
	infoEnc, err := AES128CBCEncrypt(aesKey, aesKey, blobJSON)
	if err != nil {
		return nil, err
	}
	keyEnc, err := rsa.EncryptPKCS1v15(rand.Reader, pub, aesKey)
	if err != nil {
		return nil, err
	}
	infoB64 := base64.StdEncoding.EncodeToString(infoEnc)
	keyB64 := base64.StdEncoding.EncodeToString(keyEnc)

	reqID := strings.ReplaceAll(httpx.NewUUIDv4(), "-", "")
	if ts == 0 {
		ts = time.Now().Unix()
	}
	payloadJSON, _ := json.Marshal(map[string]string{
		"version":     "v1",
		"requestId":   reqID,
		"info":        infoB64,
		"cosyVersion": CosyVersion,
		"ideVersion":  "",
	})
	payloadB64 := base64.StdEncoding.EncodeToString(payloadJSON)
	sig := CosySignature(payloadB64, keyB64, ts, wireBody, SignPath(rawURL))

	return map[string]string{
		"Accept":                "application/json",
		"Accept-Encoding":       "identity",
		"Content-Type":          "application/json",
		"Authorization":         "Bearer COSY." + payloadB64 + "." + sig,
		"Cosy-Business-Product": "app",
		"Cosy-Business-Type":    "agent",
		"Cosy-ClientIp":         user.MachineID,
		"Cosy-ClientType":       "10",
		"Cosy-Data-Policy":      "disagree",
		"Cosy-Date":             strconv.FormatInt(ts, 10),
		"Cosy-Key":              keyB64,
		"Cosy-MachineId":        user.MachineID,
		"Cosy-MachineToken":     user.MachineID,
		"Cosy-MachineType":      "5",
		"Cosy-MachineOS":        machineOS(),
		"Cosy-Scene":            "app",
		"Cosy-User":             user.UID,
		"Cosy-Version":          CosyVersion,
		"Login-Version":         "v2",
	}, nil
}
