package modelstore

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// Separate from the speech catalogue so bulk installs and probes never opt in.
const TitleModelID = "qwen3.5-0.8b-q4_k_m"
const titleHash = "9f4064917fca2efcf8741db875a9c0ff0920264200dbd8dbd27e3ff63df79a28"

const titleKey = "models/files/" + titleHash + "/" + TitleModelID + ".gguf.zst"

var titleWeights = Artifact{
	Key: titleKey, URL: "https://dist.gocassini.com/" + titleKey,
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

func (s *Store) InstallTitleModel(ctx context.Context) error {
	return s.locked(ctx, func() error {
		path := titlePath(s.Root)
		dir := filepath.Dir(path)
		part := path + ".part"
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
		if err := removeTempFiles(dir); err != nil {
			return err
		}
		// Older installers used random, non-resumable staging files.
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			legacy, _ := filepath.Match(".title-*.zst", entry.Name())
			if (legacy || filepath.Ext(entry.Name()) == ".tmp") && !entry.IsDir() {
				if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil {
					return err
				}
			}
		}
		cleanup := func() {
			os.Remove(part)
			os.Remove(part + ".json")
		}
		if _, err := VerifiedTitleModel(ctx, s.Root); err == nil {
			cleanup()
			return nil
		}
		if s.NoDownload {
			return fmt.Errorf("model downloads are disabled (missing %s)", TitleModelID)
		}
		a := titleWeights
		remaining := a.Size
		if st, err := os.Stat(part); err == nil && st.Size() <= a.Size {
			remaining -= st.Size()
		}
		if err := checkSpace(dir, remaining+a.UncompressedSize); err != nil {
			return err
		}
		file := filepath.Base(path)
		if err := s.download(ctx, a, part, func(n int64) {
			s.emit("downloading", file, n, a.Size, 0)
		}); err != nil {
			return err // Keep the checkpoint for the next install.
		}
		s.emit("verifying", file, a.Size, a.Size, 0)
		if err := verifyFile(ctx, part, a.Size, a.SHA256); err != nil {
			if ctx.Err() == nil {
				cleanup()
			}
			return err
		}
		s.emit("unpacking", file, a.Size, a.Size, 0)
		if err := decompress(ctx, part, path, a); err != nil {
			return err
		}
		cleanup()
		return nil
	})
}
