package embedding

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"

	ort "github.com/yalue/onnxruntime_go"
)

const coreMLCacheName = "c0wrk-coreml"

func coreMLProgramOptions(dir string) map[string]string {
	opts := map[string]string{"ModelFormat": "MLProgram"}
	if dir != "" {
		opts["ModelCacheDirectory"] = dir
	}
	return opts
}

// ORT's default key for in-memory models can omit weights and dimensions.
// Hash the already-specialized bytes, not a second read of the model file.
func coreMLCacheKey(model []byte, version string) string {
	h := sha256.New()
	h.Write([]byte("MLProgram-v1\x00" + runtime.GOARCH + "\x00" + version + "\x00"))
	h.Write(model)
	return hex.EncodeToString(h.Sum(nil))
}

// Called on the ORT thread. Keep the validated uncached options for a retry.
func (e *Embedder) openCoreMLProgram(model []byte, seqLen int) (*onnxSession, error) {
	root, err := os.UserCacheDir()
	open := func(dir string) (*onnxSession, error) {
		opts := e.sessOpts
		if dir != "" {
			cached, err := buildSessionOptionsForModel(ExecutionProviderCoreML, e.libraryPath, e.deviceID,
				e.intraOpThreads, e.disableCPUMemArena, coreMLProgramOptions(dir))
			if err != nil {
				return nil, err
			}
			defer func() { _ = cached.Destroy() }()
			opts = cached
		}
		return openONNXSession(e.modelPath, model, coreMLRows, seqLen, e.hiddenDim, opts, e.telemetry)
	}
	if err != nil || !filepath.IsAbs(root) {
		e.logger.Debug("CoreML user cache unavailable", "error", err)
		return open("")
	}
	return withCoreMLCache(filepath.Join(root, coreMLCacheName), coreMLCacheKey(model, ort.GetVersion()), e.logger, open)
}

func withCoreMLCache(root, key string, logger *slog.Logger, open func(string) (*onnxSession, error)) (*onnxSession, error) {
	dir := filepath.Join(root, key)
	ready := filepath.Join(dir, ".ready")
	owner, err := prepareCoreMLCache(root, dir, ready)
	if err != nil {
		logger.Debug("CoreML model cache unavailable", "error", err)
		return open("")
	}
	sess, err := open(dir)
	if err != nil {
		if owner {
			if cleanupErr := os.RemoveAll(dir); cleanupErr != nil {
				logger.Debug("removing incomplete CoreML cache", "error", cleanupErr)
			}
		}
		logger.Warn("CoreML session creation failed with model cache; retrying without cache", "error", err)
		return open("")
	}
	if owner {
		// Renaming the model directory costs another compilation on first reuse.
		if err := os.Mkdir(ready, 0o700); err != nil {
			logger.Debug("CoreML model cache not published", "error", err)
		}
	}
	return sess, nil
}

// Only the process winning Mkdir may populate a new entry. Other processes
// bypass an incomplete entry rather than blocking the ORT thread.
func prepareCoreMLCache(root, dir, ready string) (bool, error) {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return false, err
	}
	if err := privateCoreMLDir(root); err != nil {
		return false, err
	}
	if err := os.Mkdir(dir, 0o700); err == nil {
		return true, nil
	} else if !errors.Is(err, os.ErrExist) {
		return false, err
	}
	if err := privateCoreMLDir(dir); err != nil {
		return false, err
	}
	return false, privateCoreMLDir(ready)
}

func privateCoreMLDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return errors.New("expected a private CoreML cache directory")
	}
	return nil
}
