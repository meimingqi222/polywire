package main

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/meimingqi222/polywire/kernel/update"
	"github.com/wailsapp/wails/v3/pkg/updater"
)

// polywireUpdateProvider adapts Polywire's release update.json feed to the
// Wails v3 updater. Wails handles checksum verification, archive extraction,
// staging, and the platform-specific restart/swap helper.
type polywireUpdateProvider struct {
	feedURL string
}

func (p *polywireUpdateProvider) Name() string { return "polywire" }

func (p *polywireUpdateProvider) Check(ctx context.Context, req updater.CheckRequest) (*updater.Release, error) {
	checker := update.NewChecker()
	if feed := strings.TrimSpace(p.feedURL); feed != "" {
		checker.FeedURL = feed
	}
	st, err := checker.CheckFlavor(ctx, req.CurrentVersion, "desktop")
	if err != nil {
		return nil, err
	}
	if !st.UpdateAvailable {
		return nil, nil
	}
	digest, err := hex.DecodeString(st.SHA256)
	if err != nil {
		return nil, fmt.Errorf("invalid update sha256: %w", err)
	}
	return &updater.Release{
		Version: st.LatestVersion,
		Name:    "Polywire " + st.LatestVersion,
		Notes:   st.Notes,
		Artifact: updater.Artifact{
			Filename: st.AssetName,
			Size:     st.Size,
			Platform: req.Platform,
			Arch:     req.Arch,
		},
		Verification: &updater.Verification{
			DigestAlgo: "sha256",
			Digest:     digest,
		},
		Metadata: map[string]any{"url": st.DownloadURL},
	}, nil
}

func (p *polywireUpdateProvider) Download(ctx context.Context, r *updater.Release, dst io.Writer, onProgress func(written, total int64)) error {
	assetURL, _ := r.Metadata["url"].(string)
	if assetURL == "" {
		return fmt.Errorf("update asset URL missing")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, assetURL, nil)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 10 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download update HTTP %d", resp.StatusCode)
	}
	total := r.Artifact.Size
	if total <= 0 {
		total = resp.ContentLength
	}
	buf := make([]byte, 64*1024)
	var written int64
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return werr
			}
			written += int64(n)
			if onProgress != nil {
				onProgress(written, total)
			}
		}
		if rerr != nil {
			if rerr == io.EOF {
				return nil
			}
			return rerr
		}
	}
}
