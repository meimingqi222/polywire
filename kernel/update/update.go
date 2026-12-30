// Package update implements Polywire's self-update check and installation.
// Release metadata lives in update.json on the GitHub Release; downloads are
// full release archives with HTTP Range resume (incremental transfer) and
// SHA-256 verification before any replacement.
package update

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	DefaultFeedURL = "https://github.com/meimingqi222/polywire/releases/latest/download/update.json"
	EnvFeedURL     = "POLYWIRE_UPDATE_FEED"
)

// Asset describes one downloadable release archive.
type Asset struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Manifest is update.json published with every GitHub Release.
type Manifest struct {
	Version string  `json:"version"`
	Tag     string  `json:"tag,omitempty"`
	Notes   string  `json:"notes,omitempty"`
	Assets  []Asset `json:"assets"`
}

// Status describes the result of an update check.
type Status struct {
	CurrentVersion  string `json:"currentVersion"`
	LatestVersion   string `json:"latestVersion,omitempty"`
	UpdateAvailable bool   `json:"updateAvailable"`
	AssetName       string `json:"assetName,omitempty"`
	DownloadURL     string `json:"downloadUrl,omitempty"`
	SHA256          string `json:"sha256,omitempty"`
	Size            int64  `json:"size,omitempty"`
	Notes           string `json:"notes,omitempty"`
}

// Checker queries release metadata and resolves the asset for the running platform.
type Checker struct {
	FeedURL string
	Client  *http.Client
}

func NewChecker() *Checker {
	feed := strings.TrimSpace(os.Getenv(EnvFeedURL))
	if feed == "" {
		feed = DefaultFeedURL
	}
	return &Checker{
		FeedURL: feed,
		Client:  &http.Client{Timeout: 15 * time.Second},
	}
}

// Check fetches update.json and compares its version with current.
func (c *Checker) Check(ctx context.Context, current string) (Status, error) {
	return c.CheckFlavor(ctx, current, "")
}

// CheckFlavor is like Check but selects the release asset for the requested
// flavor ("cli" or "desktop").
func (c *Checker) CheckFlavor(ctx context.Context, current, flavor string) (Status, error) {
	st := Status{CurrentVersion: normalizeVersion(current)}
	if c.FeedURL == "" {
		return st, errors.New("update feed URL is empty")
	}
	client := c.Client
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.FeedURL, nil)
	if err != nil {
		return st, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return st, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return st, fmt.Errorf("update feed HTTP %d", resp.StatusCode)
	}
	var m Manifest
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&m); err != nil {
		return st, fmt.Errorf("decode update.json: %w", err)
	}
	st.LatestVersion = normalizeVersion(m.Version)
	if st.LatestVersion == "" || !Newer(st.LatestVersion, st.CurrentVersion) {
		return st, nil
	}
	st.Notes = m.Notes
	asset, err := SelectAsset(m.Assets, runtime.GOOS, runtime.GOARCH, flavor)
	if err != nil {
		return st, err
	}
	st.UpdateAvailable = true
	st.AssetName = asset.Name
	st.DownloadURL = asset.URL
	st.SHA256 = asset.SHA256
	st.Size = asset.Size
	return st, nil
}

// SelectAsset picks the release archive for (goos, goarch, flavor).
// flavor defaults to "cli"; "desktop" selects the packaged desktop app.
func SelectAsset(assets []Asset, goos, goarch, flavor string) (Asset, error) {
	if flavor == "" {
		flavor = "cli"
	}
	for _, a := range assets {
		n := strings.ToLower(a.Name)
		if flavor == "desktop" {
			switch goos {
			case "darwin":
				// macOS desktop is shipped as Polywire-<ver>-macos-universal2.zip.
				if strings.Contains(n, "macos-universal2") && strings.HasSuffix(n, ".zip") {
					return a, nil
				}
				if strings.Contains(n, "macos-"+goarch) && strings.HasSuffix(n, ".zip") {
					return a, nil
				}
			case "windows":
				if strings.HasPrefix(n, "polywire-desktop-") && strings.Contains(n, "windows-"+goarch) &&
					(strings.HasSuffix(n, ".zip") || strings.HasSuffix(n, ".tar.gz")) {
					return a, nil
				}
			case "linux":
				if strings.HasPrefix(n, "polywire-desktop-") && strings.Contains(n, "linux-"+goarch) && strings.HasSuffix(n, ".tar.gz") {
					return a, nil
				}
			}
			continue
		}
		// CLI releases are per-arch .tar.gz archives named polywire-<ver>-<os>-<arch>.tar.gz.
		if strings.HasPrefix(n, "polywire-") && !strings.HasPrefix(n, "polywire-desktop-") &&
			strings.Contains(n, goos+"-"+goarch) && strings.HasSuffix(n, ".tar.gz") {
			return a, nil
		}
	}
	return Asset{}, fmt.Errorf("no %s update asset for %s/%s", flavor, goos, goarch)
}

func normalizeVersion(v string) string {
	v = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(v), "v"))
	if i := strings.IndexByte(v, '+'); i >= 0 {
		v = v[:i]
	}
	return v
}

// Newer reports whether a is a newer semantic version than b.
func Newer(a, b string) bool {
	a, b = normalizeVersion(a), normalizeVersion(b)
	if a == "" || a == b {
		return false
	}
	if b == "" || strings.Contains(b, "dev") {
		return true
	}
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var na, nb int
		if i < len(pa) {
			_, _ = fmt.Sscanf(pa[i], "%d", &na)
		}
		if i < len(pb) {
			_, _ = fmt.Sscanf(pb[i], "%d", &nb)
		}
		if na != nb {
			return na > nb
		}
	}
	return false
}

// Options controls download behavior.
type Options struct {
	Client      *http.Client
	PartialPath string
	Progress    func(done, total int64)
}

// Download fetches asset with HTTP Range resume into a partial file and
// verifies the full SHA-256 checksum. On success it returns the partial path.
func Download(ctx context.Context, asset Asset, opts Options) (string, error) {
	if asset.URL == "" || asset.SHA256 == "" {
		return "", errors.New("update asset missing URL or SHA256")
	}
	want, err := hex.DecodeString(asset.SHA256)
	if err != nil || len(want) != sha256.Size {
		return "", errors.New("invalid update asset SHA256")
	}
	client := opts.Client
	if client == nil {
		client = &http.Client{Timeout: 0}
	}
	partial := opts.PartialPath
	if partial == "" {
		partial = filepath.Join(os.TempDir(), "polywire-update-"+filepath.Base(asset.URL))
	}
	if err := os.MkdirAll(filepath.Dir(partial), 0o700); err != nil {
		return "", err
	}
	var have int64
	if fi, err := os.Stat(partial); err == nil && fi.Mode().IsRegular() {
		if asset.Size > 0 && fi.Size() > asset.Size {
			_ = os.Remove(partial)
		} else {
			have = fi.Size()
		}
	}
	for attempt := 0; attempt < 3; attempt++ {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, asset.URL, nil)
		if err != nil {
			return "", err
		}
		if have > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
		}
		resp, err := client.Do(req)
		if err != nil {
			if attempt == 2 {
				return "", err
			}
			time.Sleep(time.Duration(attempt+1) * time.Second)
			continue
		}
		if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && have > 0 {
			resp.Body.Close()
			_ = os.Remove(partial)
			have = 0
			continue
		}
		appendMode := false
		switch {
		case resp.StatusCode == http.StatusPartialContent && have > 0:
			if !strings.HasPrefix(resp.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", have)) {
				resp.Body.Close()
				_ = os.Remove(partial)
				have = 0
				continue
			}
			appendMode = true
		case resp.StatusCode == http.StatusOK:
			have = 0
		case resp.StatusCode >= 200 && resp.StatusCode < 300:
			resp.Body.Close()
			return "", fmt.Errorf("download HTTP %d", resp.StatusCode)
		default:
			resp.Body.Close()
			return "", fmt.Errorf("download HTTP %d", resp.StatusCode)
		}
		flag := os.O_WRONLY | os.O_CREATE | os.O_TRUNC
		if appendMode {
			flag = os.O_WRONLY | os.O_APPEND
		}
		f, err := os.OpenFile(partial, flag, 0o600)
		if err != nil {
			resp.Body.Close()
			return "", err
		}
		_, copyErr := io.CopyBuffer(f, io.TeeReader(resp.Body, &countWriter{done: &have, total: asset.Size, cb: opts.Progress}), make([]byte, 64*1024))
		closeErr := f.Close()
		resp.Body.Close()
		if copyErr != nil {
			if attempt == 2 {
				return "", copyErr
			}
			time.Sleep(time.Duration(attempt+1) * time.Second)
			continue
		}
		if closeErr != nil {
			return "", closeErr
		}
		if asset.Size > 0 && have != asset.Size {
			continue
		}
		break
	}
	f, err := os.Open(partial)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	if !equalBytes(h.Sum(nil), want) {
		_ = os.Remove(partial)
		return "", errors.New("downloaded update does not match its checksum")
	}
	return partial, nil
}

type countWriter struct {
	done  *int64
	total int64
	cb    func(done, total int64)
}

func (c *countWriter) Write(p []byte) (int, error) {
	*c.done += int64(len(p))
	if c.cb != nil {
		c.cb(*c.done, c.total)
	}
	return len(p), nil
}

func equalBytes(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	var diff byte
	for i := range a {
		diff |= a[i] ^ b[i]
	}
	return diff == 0
}

// ExtractBinary extracts one executable member from a .tar.gz / .zip archive
// into dest (a temp file next to the target binary).
func ExtractBinary(archivePath, dest string, wantName string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return err
	}
	var members []string
	var extract func(w io.Writer) error

	if strings.HasSuffix(strings.ToLower(archivePath), ".zip") {
		zr, err := zip.NewReader(f, stat.Size())
		if err != nil {
			return err
		}
		for _, zf := range zr.File {
			members = append(members, zf.Name)
			if matchMember(zf.Name, wantName) {
				z := zf
				extract = func(w io.Writer) error {
					rc, err := z.Open()
					if err != nil {
						return err
					}
					defer rc.Close()
					_, err = io.Copy(w, rc)
					return err
				}
			}
		}
	} else {
		gz, err := gzip.NewReader(f)
		if err != nil {
			return err
		}
		defer gz.Close()
		tr := tar.NewReader(gz)
		for {
			hdr, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return err
			}
			members = append(members, hdr.Name)
			if hdr.Typeflag == tar.TypeReg && matchMember(hdr.Name, wantName) {
				data, err := io.ReadAll(io.LimitReader(tr, 256<<20))
				if err != nil {
					return err
				}
				extract = func(w io.Writer) error {
					_, err := w.Write(data)
					return err
				}
			}
		}
	}
	if extract == nil {
		return fmt.Errorf("archive has no member matching %q (found: %v)", wantName, members)
	}
	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if err := extract(out); err != nil {
		out.Close()
		os.Remove(dest)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(dest)
		return err
	}
	return nil
}

func matchMember(path, want string) bool {
	name := strings.ToLower(filepath.Base(path))
	if want != "" {
		w := strings.ToLower(filepath.Base(want))
		base := strings.TrimSuffix(w, ".exe")
		if name == w || name == base {
			return true
		}
		// Release archives contain arch-suffixed binaries such as
		// polywire-darwin-arm64 or polywire-windows-amd64.exe.
		if strings.HasPrefix(name, base+"-") && !strings.HasPrefix(name, base+"-desktop") {
			return strings.HasSuffix(name, ".exe") == strings.HasSuffix(w, ".exe")
		}
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.HasSuffix(name, ".exe") &&
			(strings.Contains(name, "polywire") || strings.Contains(name, "desktop"))
	}
	return name == "polywire" || strings.HasPrefix(name, "polywire-") || name == "polywire-desktop" || strings.HasPrefix(name, "polywire-desktop-")
}

// ReplaceBinary atomically swaps target with staged. On Windows the target
// may be locked while executing, so a .new file is staged instead.
func ReplaceBinary(staged, target string) (pending string, err error) {
	if runtime.GOOS == "windows" {
		pending = target + ".new"
		return pending, os.Rename(staged, pending)
	}
	if err := os.Chmod(staged, 0o755); err != nil {
		return "", err
	}
	backup := target + ".bak-polywire"
	_ = os.Remove(backup)
	if err := os.Rename(target, backup); err != nil {
		return "", err
	}
	if err := os.Rename(staged, target); err != nil {
		_ = os.Rename(backup, target)
		return "", err
	}
	_ = os.Remove(backup)
	return "", nil
}
