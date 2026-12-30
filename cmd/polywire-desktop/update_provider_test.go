package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"

	"github.com/meimingqi222/polywire/kernel/update"
	"github.com/wailsapp/wails/v3/pkg/updater"
)

func desktopAssetNameForTest(goos, goarch string) string {
	switch goos {
	case "darwin":
		return "Polywire-9.9.9-macos-universal2.zip"
	case "windows":
		return "polywire-desktop-9.9.9-windows-" + goarch + ".zip"
	case "linux":
		return "polywire-desktop-9.9.9-linux-" + goarch + ".tar.gz"
	default:
		return ""
	}
}

func TestPolywireUpdateProviderCheckAndDownload(t *testing.T) {
	assetName := desktopAssetNameForTest(runtime.GOOS, runtime.GOARCH)
	if assetName == "" {
		t.Skipf("unsupported test platform %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	payload := []byte("fake desktop update payload")
	sum := sha256.Sum256(payload)
	var serverURL string
	mux := http.NewServeMux()
	mux.HandleFunc("/update.json", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(update.Manifest{
			Version: "9.9.9",
			Tag:     "v9.9.9",
			Notes:   "## 更新内容\n- 测试说明",
			Assets: []update.Asset{{
				Name:   assetName,
				URL:    serverURL + "/asset",
				Size:   int64(len(payload)),
				SHA256: hex.EncodeToString(sum[:]),
			}},
		})
	})
	mux.HandleFunc("/asset", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	serverURL = srv.URL

	p := &polywireUpdateProvider{feedURL: srv.URL + "/update.json"}
	rel, err := p.Check(context.Background(), updater.CheckRequest{
		CurrentVersion: "1.0.0",
		Platform:       runtime.GOOS,
		Arch:           runtime.GOARCH,
	})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if rel == nil {
		t.Fatal("Check returned nil release, want update")
	}
	if rel.Version != "9.9.9" || rel.Artifact.Filename != assetName {
		t.Fatalf("release = %+v, want version 9.9.9 artifact %s", rel, assetName)
	}
	if rel.Notes != "## 更新内容\n- 测试说明" {
		t.Fatalf("release notes = %q", rel.Notes)
	}
	if rel.Verification == nil || rel.Verification.DigestAlgo != "sha256" {
		t.Fatalf("verification = %+v, want sha256", rel.Verification)
	}
	if got := hex.EncodeToString(rel.Verification.Digest); got != hex.EncodeToString(sum[:]) {
		t.Fatalf("digest = %s, want %s", got, hex.EncodeToString(sum[:]))
	}

	var buf bytes.Buffer
	var lastWritten, lastTotal int64
	if err := p.Download(context.Background(), rel, &buf, func(written, total int64) {
		lastWritten, lastTotal = written, total
	}); err != nil {
		t.Fatalf("Download: %v", err)
	}
	if !bytes.Equal(buf.Bytes(), payload) {
		t.Fatalf("downloaded %q, want %q", buf.Bytes(), payload)
	}
	if lastWritten != int64(len(payload)) || lastTotal != int64(len(payload)) {
		t.Fatalf("progress = %d/%d, want %d/%d", lastWritten, lastTotal, len(payload), len(payload))
	}

	upToDate, err := p.Check(context.Background(), updater.CheckRequest{
		CurrentVersion: "9.9.9",
		Platform:       runtime.GOOS,
		Arch:           runtime.GOARCH,
	})
	if err != nil {
		t.Fatalf("Check up-to-date: %v", err)
	}
	if upToDate != nil {
		t.Fatalf("Check up-to-date returned %+v, want nil", upToDate)
	}
}
