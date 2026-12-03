package session

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/google/uuid"
	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/safeio"
)

// Step-image externalization at the persistence boundary: agent.Step.Images
// blocks carry inline base64 while a task runs, but base64 NEVER reaches
// SQLite — marshalStepsExternalized writes each block's bytes to the owning
// session's images dir (tool-<uuid>.<ext>, next to attachment images) and
// persists path + media type + dimensions instead; unmarshalStepsReified is
// the restore half, re-encoding the blocks from disk. A missing or unreadable
// file, or one whose byte count contradicts the persisted reference (a
// truncated store file), degrades to a text placeholder appended to the
// step's observation — restore never fails because one image went bad. An
// UNWIRED adapter (lookup-only flows: status polls, state
// reads) has no dir to resolve the basename against and skips the block at
// Debug — the file is not known to be missing, so no placeholder is
// fabricated and no warning is raised. See
// specs/domains/session-lifecycle.md (persistence, Agent-Read Images).

// persistedStepImage is the DB form of one step image: either the
// externalized on-disk reference (Path is a basename inside the owning
// session's images dir — the fork copies the files, the JSON rows survive
// verbatim) or the legacy inline block for rows written before
// externalization (no ImageB64 is ever written by this code).
type persistedStepImage struct {
	Type      string `json:"type,omitempty"`
	Text      string `json:"text,omitempty"`
	ImageB64  string `json:"image_b64,omitempty"`
	MediaType string `json:"media_type,omitempty"`
	Path      string `json:"path,omitempty"`
	Width     int    `json:"width,omitempty"`
	Height    int    `json:"height,omitempty"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
}

// persistedStep shadows agent.Step for DB JSON with Images replaced by
// on-disk references. The outer Images field sits at JSON depth 0 and the
// embedded agent.Step's at depth 1, so encoding/json resolves the name
// conflict to the outer field for both marshal and unmarshal — the inline
// blocks never leak into the persisted bytes.
type persistedStep struct {
	agent.Step
	Images []persistedStepImage `json:"images,omitempty"`
}

// missingStepImageNote is the text placeholder substituted for a step image
// whose file is gone at restore time.
const missingStepImageNote = "[image unavailable — image file missing: %s]"

// corruptStepImageNote is the text placeholder substituted for a step image
// whose restored bytes do not match the persisted size — a truncated or
// otherwise damaged store file would silently re-encode into a corrupt
// image block riding into the LLM context.
const corruptStepImageNote = "[image unavailable — stored image file is corrupt: %s]"

// marshalStepsExternalized marshals steps for SQLite, externalizing every
// inline image block into imagesDir first. An empty imagesDir (resolver not
// wired) keeps the legacy inline marshal — unwired adapters (lookups, tests)
// behave byte-for-byte like before. A write failure fails the persist (the
// blackboard's persistSafe logs it) rather than letting base64 slip into the
// row or silently dropping the image. root is the containment boundary the
// images dir must stay within (the agent dir, mirroring the attachment
// path's MkdirAllRealWithin) — an empty root with a wired dir fails closed
// rather than creating the store unbounded.
func marshalStepsExternalized(steps []agent.Step, root, imagesDir string, log *slog.Logger) ([]byte, error) {
	out := make([]persistedStep, len(steps))
	for i := range steps {
		out[i] = persistedStep{Step: steps[i]}
		if len(steps[i].Images) == 0 {
			continue
		}
		if imagesDir == "" {
			// Unwired adapter (lookups, bare test adapters): legacy inline
			// passthrough, byte-for-byte the pre-externalization shape.
			out[i].Images = inlineStepImages(steps[i].Images)
			continue
		}
		refs, err := externalizeStepImages(steps[i].Images, root, imagesDir)
		if err != nil {
			return nil, err
		}
		out[i].Images = refs
	}
	return json.Marshal(out)
}

// inlineStepImages copies content blocks into their DB shadow unchanged —
// the legacy inline-base64 form.
func inlineStepImages(blocks []llm.ContentBlock) []persistedStepImage {
	out := make([]persistedStepImage, len(blocks))
	for i, block := range blocks {
		out[i] = persistedStepImage{
			Type:      block.Type,
			Text:      block.Text,
			ImageB64:  block.ImageB64,
			MediaType: block.MediaType,
		}
	}
	return out
}

// externalizeStepImages writes each inline image block's bytes to imagesDir
// as tool-<uuid>.<ext> and returns its DB reference. The UUID is
// content-derived (uuid.NewSHA1 over the bytes) so re-persisting the same
// step or trajectory overwrites its file instead of accumulating orphans,
// while keeping the disclosed tool-<uuid> naming. Non-image blocks pass
// through as text-only references so no list position is lost. The store's
// creation is bound to root (the agent dir) via MkdirAllRealWithin — the
// same containment contract as the attachment path
// (backend/session/manager_attachment.go): only real directories are
// created and a pre-existing link resolving outside the boundary is
// refused, so a planted link can never divert tool-image persistence
// outside the operator tree.
func externalizeStepImages(blocks []llm.ContentBlock, root, imagesDir string) ([]persistedStepImage, error) {
	refs := make([]persistedStepImage, 0, len(blocks))
	for _, block := range blocks {
		if block.Type != "image" || block.ImageB64 == "" {
			refs = append(refs, persistedStepImage{Type: block.Type, Text: block.Text})
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(block.ImageB64)
		if err != nil {
			return nil, fmt.Errorf("decode step image: %w", err)
		}
		mediaType := block.MediaType
		if mediaType == "" {
			mediaType = "image/jpeg"
		}
		name := "tool-" + uuid.NewSHA1(uuid.NameSpaceOID, raw).String() + imageFileExtension(mediaType)
		if err := safeio.MkdirAllRealWithin(root, imagesDir, 0o755); err != nil {
			return nil, fmt.Errorf("create images dir: %w", err)
		}
		if err := safeio.WriteFile(filepath.Join(imagesDir, name), raw, 0o644); err != nil {
			return nil, fmt.Errorf("write step image: %w", err)
		}
		width, height := imageDimensions(raw)
		refs = append(refs, persistedStepImage{
			Type:      "image",
			MediaType: mediaType,
			Path:      name,
			Width:     width,
			Height:    height,
			SizeBytes: int64(len(raw)),
		})
	}
	return refs, nil
}

// unmarshalStepsReified is the restore half of externalization: DB step JSON
// comes back as agent.Step with image blocks re-encoded from the owning
// session's images dir. Legacy inline rows (ImageB64 present, no Path) pass
// through unchanged. Refs whose file is gone or whose bytes fail the
// persisted size check (wired dir, read error or truncation) degrade to a
// text placeholder appended to the step's observation — never an error;
// an unwired dir (lookup-only adapter) skips the block at Debug instead.
func unmarshalStepsReified(data []byte, imagesDir string, log *slog.Logger) ([]agent.Step, error) {
	var persisted []persistedStep
	if err := json.Unmarshal(data, &persisted); err != nil {
		return nil, err
	}
	out := make([]agent.Step, len(persisted))
	for i := range persisted {
		st := persisted[i].Step
		if len(persisted[i].Images) > 0 {
			st.Images = reifyStepImages(persisted[i].Images, imagesDir, log, &st)
		}
		out[i] = st
	}
	return out, nil
}

// reifyStepImages rebuilds the content blocks from their DB references.
// Caller-owned st receives the placeholder notes for missing or corrupt
// files so both the LLM context and any step renderer see them.
func reifyStepImages(refs []persistedStepImage, imagesDir string, log *slog.Logger, st *agent.Step) []llm.ContentBlock {
	blocks := make([]llm.ContentBlock, 0, len(refs))
	for _, ref := range refs {
		switch {
		case ref.Path != "":
			raw, err := readStepImageFile(ref.Path, imagesDir)
			if err != nil {
				if errors.Is(err, errImagesDirUnwired) {
					// Lookup-only adapter (status polls, blackboard-state
					// reads): there is no session dir to resolve against, so
					// the file is NOT known to be missing — skip quietly
					// instead of fabricating a placeholder and a warning.
					log.Debug("step image reference skipped: adapter has no images dir wired",
						"path", ref.Path)
					continue
				}
				log.Warn("step image file missing at restore; substituting placeholder",
					"path", ref.Path, "error", err)
				st.Observation += "\n" + fmt.Sprintf(missingStepImageNote, ref.Path)
				continue
			}
			mediaType := ref.MediaType
			if mediaType == "" {
				mediaType = "image/jpeg"
			}
			if ref.SizeBytes > 0 && int64(len(raw)) != ref.SizeBytes {
				// The corrupt-file twin of the missing-file case above: the
				// store file exists but its byte count contradicts the
				// persisted reference (a truncated or damaged file), so
				// re-encoding it would hand the model a corrupt image block
				// without any signal. Same degrade: Warn + placeholder.
				log.Warn("step image file size mismatch at restore; substituting placeholder",
					"path", ref.Path, "expected_bytes", ref.SizeBytes, "actual_bytes", len(raw))
				st.Observation += "\n" + fmt.Sprintf(corruptStepImageNote, ref.Path)
				continue
			}
			blocks = append(blocks, llm.ContentBlock{
				Type:      "image",
				ImageB64:  base64.StdEncoding.EncodeToString(raw),
				MediaType: mediaType,
			})
		case ref.ImageB64 != "":
			// Legacy inline row written before externalization.
			blocks = append(blocks, llm.ContentBlock{
				Type:      ref.Type,
				Text:      ref.Text,
				ImageB64:  ref.ImageB64,
				MediaType: ref.MediaType,
			})
		default:
			blocks = append(blocks, llm.ContentBlock{Type: ref.Type, Text: ref.Text})
		}
	}
	if len(blocks) == 0 {
		return nil
	}
	return blocks
}

// errImagesDirUnwired marks an adapter built without SetImagesDir: a lookup
// flow has no session images dir to resolve the persisted basename against.
var errImagesDirUnwired = errors.New("no images dir wired for this adapter")

// readStepImageFile reads a referenced step image; an unwired images dir
// (empty) reports errImagesDirUnwired rather than a file error. The name is
// accepted only as a plain basename: the writer persists nothing but
// tool-<uuid>.<ext> basenames, so a row carrying separators or a "."/".."
// component is corrupt or tampered and is rejected before the join — it
// surfaces as an ordinary read error and takes the missing-file placeholder
// path instead of resolving outside the session's images dir. The open
// itself is kernel-side no-follow (safeio.ReadFileNoFollow): an
// Lstat-then-ReadFile pair would leave a window where a symlink swapped in
// between the two calls IS followed and its target's bytes ride a restored
// step into the model context; the Lstat here only CLASSIFIES an
// already-refused open for the error message and cannot reintroduce the
// window. Every read error takes the missing-file placeholder path.
func readStepImageFile(name, imagesDir string) ([]byte, error) {
	if imagesDir == "" {
		return nil, errImagesDirUnwired
	}
	if name == "" || name != filepath.Base(name) || name == "." || name == ".." {
		return nil, fmt.Errorf("step image ref %q is not a plain basename", name)
	}
	target := filepath.Join(imagesDir, name)
	data, err := safeio.ReadFileNoFollow(target)
	if err != nil {
		if fi, lerr := os.Lstat(target); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("step image ref %q is a symlink and is not followed", name)
		}
		return nil, err
	}
	return data, nil
}

// imageDimensions parses the image header only (DecodeConfig — no pixel
// buffer); 0, 0 when the bytes are not a decodable image. The gif/png/webp
// decoders are registered by image_processor.go's blank imports, jpeg by its
// direct import.
func imageDimensions(raw []byte) (width, height int) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return 0, 0
	}
	return cfg.Width, cfg.Height
}
