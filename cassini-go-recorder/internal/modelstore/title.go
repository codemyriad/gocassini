package modelstore

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// Separate from the speech catalogue so bulk installs and probes never opt in.
const TitleModelID = "qwen3.5-0.8b-q4_k_m"
const titleHash = "9f4064917fca2efcf8741db875a9c0ff0920264200dbd8dbd27e3ff63df79a28"

var titleWeights = Artifact{
	URL:  "https://dist.gocassini.com/models/files/" + titleHash + "/" + TitleModelID + ".gguf.zst",
	Size: 519806807, SHA256: titleHash,
	UncompressedSize: 532517120, UncompressedSHA256: "bd258782e35f7f458f8aced1adc053e6e92e89bc735ba3be89d38a06121dc517",
}

func TitleModelSizes() (int64, int64) { return titleWeights.Size, titleWeights.UncompressedSize }

func titlePath(root string) string {
	return filepath.Join(root, "models", TitleModelID, TitleModelID+".gguf")
}

// VerifiedTitleModel never fetches or trusts a previous process's receipt.
func VerifiedTitleModel(ctx context.Context, root string) (string, error) {
	path := titlePath(root)
	if err := verifyFile(ctx, path, titleWeights.UncompressedSize, titleWeights.UncompressedSHA256); err != nil {
		return "", err
	}
	return path, checkSpace(filepath.Dir(path), 0)
}

func InstallTitleModel(ctx context.Context, root string) error {
	return (&Store{Root: root}).locked(ctx, func() error {
		if _, err := VerifiedTitleModel(ctx, root); err == nil {
			return nil
		}
		client := &http.Client{Timeout: 30 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		return downloadTitle(ctx, client, titleWeights, titlePath(root))
	})
}

func downloadTitle(ctx context.Context, client *http.Client, a Artifact, path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if err := checkSpace(dir, a.Size+a.UncompressedSize); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Range") != "" || (resp.ContentLength >= 0 && resp.ContentLength != a.Size) {
		return fmt.Errorf("invalid title model response: HTTP %d, length %d", resp.StatusCode, resp.ContentLength)
	}
	tmp, err := os.CreateTemp(dir, ".title-*.zst")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	// Limit the HTTP reader itself. writeVerified's extra-byte check is for local files.
	_, err = io.CopyN(tmp, &contextReader{ctx, resp.Body}, a.Size)
	closeErr := tmp.Close()
	if err != nil {
		return fmt.Errorf("download title model: %w", err)
	}
	if closeErr != nil {
		return closeErr
	}
	if err := verifyFile(ctx, tmp.Name(), a.Size, a.SHA256); err != nil {
		return err
	}
	return decompress(ctx, tmp.Name(), path, a)
}
