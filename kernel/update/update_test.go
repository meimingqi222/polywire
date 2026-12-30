package update

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func newArchive(t *testing.T, name, content string) []byte {
	return newArchiveMember(t, name, "polywire", content)
}

func newArchiveMember(t *testing.T, name, member, content string) []byte {
	t.Helper()
	var buf bytes.Buffer
	if strings.HasSuffix(name, ".zip") {
		zw := zip.NewWriter(&buf)
		w, err := zw.Create(member)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
	} else {
		gw := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gw)
		if err := tw.WriteHeader(&tar.Header{Name: member, Mode: 0o755, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gw.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return buf.Bytes()
}

func TestExtractBinaryArchSuffixedMembers(t *testing.T) {
	cases := []struct {
		archive, member, want string
	}{
		{"polywire.tar.gz", "polywire-linux-amd64", "polywire"},
		{"polywire.tar.gz", "polywire-windows-amd64.exe", "polywire.exe"},
		{"polywire-desktop.tar.gz", "polywire-desktop-linux-amd64", "polywire-desktop"},
	}
	for _, c := range cases {
		payload := newArchiveMember(t, c.archive, c.member, "arch-binary")
		arc := filepath.Join(t.TempDir(), c.archive)
		if err := os.WriteFile(arc, payload, 0o600); err != nil {
			t.Fatal(err)
		}
		dest := filepath.Join(t.TempDir(), c.want)
		if err := ExtractBinary(arc, dest, c.want); err != nil {
			t.Fatalf("%s/%s: %v", c.archive, c.member, err)
		}
		b, err := os.ReadFile(dest)
		if err != nil || string(b) != "arch-binary" {
			t.Fatalf("%s/%s extracted %q err=%v", c.archive, c.member, string(b), err)
		}
	}
}

func TestNewer(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"0.2.1", "0.2.0", true},
		{"v0.3.0", "0.2.9", true},
		{"0.2.0", "0.2.0", false},
		{"0.1.9", "0.2.0", false},
		{"0.2.0", "0.2.0-dev", true},
		{"", "0.2.0", false},
	}
	for _, c := range cases {
		if got := Newer(c.a, c.b); got != c.want {
			t.Errorf("Newer(%q,%q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestSelectAsset(t *testing.T) {
	assets := []Asset{
		{Name: "polywire-0.1.0-darwin-arm64.tar.gz"},
		{Name: "polywire-0.1.0-darwin-amd64.tar.gz"},
		{Name: "Polywire-0.1.0-macos-universal2.zip"},
		{Name: "polywire-0.1.0-linux-amd64.tar.gz"},
		{Name: "polywire-desktop-0.1.0-linux-amd64.tar.gz"},
		{Name: "polywire-0.1.0-windows-amd64.tar.gz"},
		{Name: "polywire-desktop-0.1.0-windows-amd64.zip"},
	}
	cases := []struct {
		goos, goarch, flavor, want string
	}{
		{"darwin", "arm64", "", "polywire-0.1.0-darwin-arm64.tar.gz"},
		{"darwin", "arm64", "cli", "polywire-0.1.0-darwin-arm64.tar.gz"},
		{"darwin", "amd64", "cli", "polywire-0.1.0-darwin-amd64.tar.gz"},
		{"darwin", "arm64", "desktop", "Polywire-0.1.0-macos-universal2.zip"},
		{"linux", "amd64", "", "polywire-0.1.0-linux-amd64.tar.gz"},
		{"linux", "amd64", "desktop", "polywire-desktop-0.1.0-linux-amd64.tar.gz"},
		{"windows", "amd64", "cli", "polywire-0.1.0-windows-amd64.tar.gz"},
		{"windows", "amd64", "desktop", "polywire-desktop-0.1.0-windows-amd64.zip"},
	}
	for _, c := range cases {
		a, err := SelectAsset(assets, c.goos, c.goarch, c.flavor)
		if err != nil || a.Name != c.want {
			t.Fatalf("SelectAsset(%s,%s,%s) = %+v, %v; want %s", c.goos, c.goarch, c.flavor, a, err, c.want)
		}
	}
	if _, err := SelectAsset(assets, "linux", "arm64", ""); err == nil {
		t.Fatal("expected missing asset error")
	}
	if _, err := SelectAsset(assets, "windows", "arm64", "cli"); err == nil {
		t.Fatal("expected missing Windows arm64 CLI asset error")
	}
}

func TestDownloadRangeResumeAndVerify(t *testing.T) {
	payload := newArchive(t, "linux-amd64.tar.gz", "new-binary")
	sum := sha256.Sum256(payload)
	cut := len(payload) / 2
	var ranges int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rg := r.Header.Get("Range"); rg != "" {
			atomic.AddInt32(&ranges, 1)
			var start int
			_, _ = fmt.Sscanf(rg, "bytes=%d-", &start)
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(payload)-1, len(payload)))
			w.Header().Set("Content-Length", fmt.Sprint(len(payload)-start))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[start:])
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(payload)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload[:cut])
	}))
	defer srv.Close()

	partial := filepath.Join(t.TempDir(), "update.part")
	if err := os.WriteFile(partial, payload[:cut], 0o600); err != nil {
		t.Fatal(err)
	}
	asset := Asset{Name: "polywire.tar.gz", URL: srv.URL, Size: int64(len(payload)), SHA256: hex.EncodeToString(sum[:])}
	got, err := Download(context.Background(), asset, Options{Client: srv.Client(), PartialPath: partial})
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	if atomic.LoadInt32(&ranges) != 1 {
		t.Fatalf("expected 1 Range request, got %d", ranges)
	}
	b, err := os.ReadFile(got)
	if err != nil || !bytes.Equal(b, payload) {
		t.Fatalf("resumed content mismatch: %v", err)
	}
	asset.SHA256 = strings.Repeat("0", 64)
	if _, err := Download(context.Background(), asset, Options{Client: srv.Client(), PartialPath: partial}); err == nil {
		t.Fatal("expected checksum mismatch error")
	}
}

func TestExtractBinary(t *testing.T) {
	for _, name := range []string{"polywire.tar.gz", "polywire.zip"} {
		payload := newArchive(t, name, "hello-binary")
		arc := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(arc, payload, 0o600); err != nil {
			t.Fatal(err)
		}
		dest := filepath.Join(t.TempDir(), "polywire")
		if err := ExtractBinary(arc, dest, "polywire"); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		b, err := os.ReadFile(dest)
		if err != nil || string(b) != "hello-binary" {
			t.Fatalf("%s: extracted %q err=%v", name, string(b), err)
		}
	}
}
