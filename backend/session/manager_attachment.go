package session

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/core/conductor"
	"github.com/v0lka/c0wrk/core/markitdown"
	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/safeio"
)

// attachmentConvertTimeout is the per-file budget for a single markitdown
// conversion when the Manager lazily initializes its converter.
const attachmentConvertTimeout = 2 * time.Minute

// AttachmentInfo is a metadata-only view of a pending attachment; the
// converted markdown is excluded so it never reaches the UI (only the
// orchestrator reads it via the blackboard).
type AttachmentInfo struct {
	ID           string `json:"id"`
	OriginalName string `json:"original_name"`
	Format       string `json:"format"`
	SizeBytes    int64  `json:"size_bytes"`
	IsImage      bool   `json:"is_image"`
	Thumbnail    string `json:"thumbnail,omitempty"` // JPEG data URI for image attachments
	// Path is the on-disk location of a staged image (absent for documents);
	// the UI mirrors it into the optimistic user-message metadata so
	// thumbnails render immediately.
	Path string `json:"path,omitempty"`
	// MediaType is the staged image's MIME type; with Path it lets the UI
	// build a complete StoredImageMetadata record optimistically.
	MediaType string `json:"media_type,omitempty"`
}

// AttachmentFailure describes a single file that could not be converted or
// staged, surfaced to the UI so the user knows which picks were rejected.
type AttachmentFailure struct {
	Path  string `json:"path"`
	Error string `json:"error"`
}

// AttachmentsChangedData is the payload of "attachments:changed". Attachments
// is the full current pending list (the UI replaces its store); Failed carries
// the most recent attach operation's per-file failures.
type AttachmentsChangedData struct {
	Attachments []AttachmentInfo    `json:"attachments"`
	Failed      []AttachmentFailure `json:"failed,omitempty"`
}

// isImageFormat reports whether the given normalized format (lowercase, no dot)
// is one of the image formats supported by processImage.
func isImageFormat(format string) bool {
	switch format {
	case "png", "jpg", "jpeg", "gif", "webp":
		return true
	default:
		return false
	}
}

// toAttachmentInfos returns a defensive metadata-only copy of the given
// attachments, suitable for the event payload or RPC return.
func toAttachmentInfos(attachments []conductor.Attachment) []AttachmentInfo {
	out := make([]AttachmentInfo, 0, len(attachments))
	for _, a := range attachments {
		out = append(out, AttachmentInfo{
			ID:           a.ID,
			OriginalName: a.OriginalName,
			Format:       a.Format,
			SizeBytes:    a.SizeBytes,
			IsImage:      isImageFormat(a.Format),
		})
	}
	return out
}

// combinedAttachmentInfos builds the unified metadata-only list from document
// and image attachments; the caller must pass freshly-snapshotted slices (or
// hold session.mu).
func combinedAttachmentInfos(docs []conductor.Attachment, images []ImageAttachment) []AttachmentInfo {
	out := toAttachmentInfos(docs)
	for _, img := range images {
		out = append(out, AttachmentInfo{
			ID:           img.ID,
			OriginalName: img.OriginalName,
			Format:       strings.TrimPrefix(img.MediaType, "image/"),
			SizeBytes:    img.SizeBytes,
			IsImage:      true,
			Thumbnail:    img.ThumbnailB64,
			Path:         img.FilePath,
			MediaType:    img.MediaType,
		})
	}
	return out
}

// imageAttachmentsToContentBlocks converts staged images into LLM image
// content blocks; nil when there are no images so HandleOptions.PendingImages
// stays zero-valued.
func imageAttachmentsToContentBlocks(images []ImageAttachment) []llm.ContentBlock {
	if len(images) == 0 {
		return nil
	}
	blocks := make([]llm.ContentBlock, 0, len(images))
	for _, img := range images {
		blocks = append(blocks, llm.ContentBlock{
			Type:      "image",
			ImageB64:  img.Base64Data,
			MediaType: img.MediaType,
		})
	}
	return blocks
}

// StoredImageMetadata is the per-image record persisted in ChatMessage.Metadata
// so images survive a restart: only the thumbnail and the on-disk path — never
// the full base64 data; restore re-reads and re-encodes the file at Path.
type StoredImageMetadata struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Thumbnail string `json:"thumbnail"`
	Path      string `json:"path"`
	MediaType string `json:"media_type"`
}

// StoredImagesMetadata is the legacy image-only metadata blob; richer messages
// use UserMessageMetadata.
type StoredImagesMetadata struct {
	Images []StoredImageMetadata `json:"images"`
}

// StoredAttachmentMeta is the per-document record persisted in
// ChatMessage.Metadata — enough (name/format/size) to render a chip on reload;
// the converted markdown lives only in the blackboard for the active task.
type StoredAttachmentMeta struct {
	OriginalName string `json:"original_name"`
	Format       string `json:"format"`
	SizeBytes    int64  `json:"size_bytes"`
}

// UserMessageMetadata is the unified metadata blob for a user message (goal
// flag + images + document summaries). Every field is omitempty so an
// image-only message keeps the legacy {"images":[...]} shape.
type UserMessageMetadata struct {
	Goal        bool                   `json:"goal,omitempty"`
	Images      []StoredImageMetadata  `json:"images,omitempty"`
	Attachments []StoredAttachmentMeta `json:"attachments,omitempty"`
}

// imageAttachmentsToStoredImages maps staged images to their persisted form;
// shared by the image-only blob and the merged user-message metadata.
func imageAttachmentsToStoredImages(images []ImageAttachment) []StoredImageMetadata {
	out := make([]StoredImageMetadata, 0, len(images))
	for _, img := range images {
		out = append(out, StoredImageMetadata{
			ID:        img.ID,
			Name:      img.OriginalName,
			Thumbnail: img.ThumbnailB64,
			Path:      img.FilePath,
			MediaType: img.MediaType,
		})
	}
	return out
}

// imageAttachmentsToMetadata builds the legacy {"images":[...]} blob for an
// image-only message; nil when there are no images.
func imageAttachmentsToMetadata(images []ImageAttachment) json.RawMessage {
	if len(images) == 0 {
		return nil
	}
	data, err := json.Marshal(StoredImagesMetadata{Images: imageAttachmentsToStoredImages(images)})
	if err != nil {
		return nil
	}
	return data
}

// PendingMessageMetadata returns the persistable metadata blob for a user
// message about to be sent (the caller-armed goal signal — toggle or a
// "/goal"/"/goal:N" prefix — OR the staged attachments); nil when none are
// present. Read before SendMessage snapshots and clears the lists.
// Image-only messages delegate to imageAttachmentsToMetadata so the blob is
// exactly {"images":[...]}.
func (m *Manager) PendingMessageMetadata(sessionID string, goal bool) (json.RawMessage, error) {
	session, err := m.getOrRestoreSession(sessionID)
	if err != nil {
		return nil, fmt.Errorf("get message metadata: %w", err)
	}
	if session == nil {
		return nil, fmt.Errorf("get message metadata: session %q not found", sessionID)
	}

	// Snapshot both pending lists under one lock (SendMessage clears them
	// right after).
	session.mu.Lock()
	images := make([]ImageAttachment, len(session.pendingImageAttachments))
	copy(images, session.pendingImageAttachments)
	docs := make([]conductor.Attachment, len(session.pendingAttachments))
	copy(docs, session.pendingAttachments)
	session.mu.Unlock()

	// No signal at all — nothing to persist.
	if !goal && len(images) == 0 && len(docs) == 0 {
		return nil, nil
	}

	// Image-only fast path: keep the legacy {"images":[...]} shape byte-for-byte
	// and reuse imageAttachmentsToMetadata.
	if !goal && len(docs) == 0 {
		return imageAttachmentsToMetadata(images), nil
	}

	md := UserMessageMetadata{Goal: goal}
	if len(images) > 0 {
		md.Images = imageAttachmentsToStoredImages(images)
	}
	if len(docs) > 0 {
		md.Attachments = make([]StoredAttachmentMeta, 0, len(docs))
		for _, d := range docs {
			md.Attachments = append(md.Attachments, StoredAttachmentMeta{
				OriginalName: d.OriginalName,
				Format:       d.Format,
				SizeBytes:    d.SizeBytes,
			})
		}
	}

	data, err := json.Marshal(md)
	if err != nil {
		return nil, err
	}
	return data, nil
}

// HasPendingAttachments backs the live-send gate: a message sent while a task
// is running cannot carry attachments (they flush only at task start), so the
// frontend API rejects the send. Memory-only — no lazy restore; false when the
// session is not resident or has nothing staged.
func (m *Manager) HasPendingAttachments(sessionID string) bool {
	m.mu.RLock()
	sess := m.sessions[sessionID]
	m.mu.RUnlock()
	if sess == nil {
		return false
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return len(sess.pendingAttachments) > 0 || len(sess.pendingImageAttachments) > 0
}

// PendingAttachmentSnapshot carries a session's staged attachments across an
// in-memory eviction (the pending lists are memory-only). The only production
// producer is the capture inside Manager.EvictSessionCarryingAttachments,
// taken under the eviction's own critical section — never build a separate
// snapshot-then-evict pair: anything staged between the two calls would be
// silently lost.
type PendingAttachmentSnapshot struct {
	Docs   []conductor.Attachment
	Images []ImageAttachment
}

// Empty reports whether the snapshot carries nothing worth restoring.
func (s *PendingAttachmentSnapshot) Empty() bool {
	return s == nil || (len(s.Docs) == 0 && len(s.Images) == 0)
}

// SnapshotPendingAttachments is a test/inspection helper: no production flow
// calls it, and it must never substitute the capture-carrying eviction (a
// snapshot outside the eviction's critical section misses the race window).
// Memory-only; nil when the session is not resident.
func (m *Manager) SnapshotPendingAttachments(sessionID string) *PendingAttachmentSnapshot {
	m.mu.RLock()
	sess := m.sessions[sessionID]
	m.mu.RUnlock()
	if sess == nil {
		return nil
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	snap := &PendingAttachmentSnapshot{
		Docs:   make([]conductor.Attachment, len(sess.pendingAttachments)),
		Images: make([]ImageAttachment, len(sess.pendingImageAttachments)),
	}
	copy(snap.Docs, sess.pendingAttachments)
	copy(snap.Images, sess.pendingImageAttachments)
	return snap
}

// RestorePendingAttachments re-stages a pre-eviction snapshot on the lazily
// restored session. Both sides re-validate manager membership after each
// append: a second eviction racing the restore (the retrying send's bind)
// would otherwise strand the snapshot items on the orphaned object — its
// capture ran before the items landed. Call only when the restore is wanted
// (right after the eviction whose flow keeps the attachments alive).
func (m *Manager) RestorePendingAttachments(sessionID string, snap *PendingAttachmentSnapshot) error {
	if snap.Empty() {
		return nil
	}
	sess, err := m.getOrRestoreSession(sessionID)
	if err != nil {
		return fmt.Errorf("restore staged attachments: %w", err)
	}
	if sess == nil {
		return fmt.Errorf("restore staged attachments: session %q not found", sessionID)
	}
	return m.restorePendingAttachments(sessionID, sess, snap)
}

// ImageSeed is the self-contained frozen image attachment: everything a
// scheduled-task firing needs to re-stage the image on its target session
// — the processed base64 encoding (the LLM's in-memory form) plus the
// persisted-chip metadata (thumbnail, name, type, size). Unlike the
// attach pipeline there is no pixel processing at seed time; the seed
// writes its own on-disk copy into the target session's images directory.
type ImageSeed struct {
	ID           string `json:"id"`
	OriginalName string `json:"original_name"`
	MediaType    string `json:"media_type"`
	Base64Data   string `json:"base64_data"`
	ThumbnailB64 string `json:"thumbnail"`
	SizeBytes    int64  `json:"size_bytes"`
}

// SeedSessionPendingAttachments stages pre-converted (frozen) attachments
// on a session — the scheduled-task dispatch path. Documents arrive with
// their converted markdown content; images arrive as processed seeds that
// are re-written into the session's images directory (each seed owns a
// fresh file: the ID is unique per firing target). Staging reuses the
// eviction-safe append (appendPendingAttachments, ID-deduped), and the
// concluding attachments:changed event carries the full staged list so an
// open dedicated session shows the incoming chips.
func (m *Manager) SeedSessionPendingAttachments(sessionID string, docs []conductor.Attachment, images []ImageSeed) error {
	sess, err := m.getOrRestoreSession(sessionID)
	if err != nil {
		return fmt.Errorf("seed attachments: %w", err)
	}
	if sess == nil {
		return fmt.Errorf("seed attachments: session %q not found", sessionID)
	}

	imageAtts := make([]ImageAttachment, 0, len(images))
	if len(images) > 0 {
		imagesDir := config.SessionImagesDir(m.agentDir, sess.ProjectID, sessionID)
		if err := safeio.MkdirAllRealWithin(m.agentDir, imagesDir, 0o755); err != nil {
			return fmt.Errorf("seed attachments: create images dir: %w", err)
		}
		for _, img := range images {
			imgPath := filepath.Join(imagesDir, img.ID+imageFileExtension(img.MediaType))
			imgBytes, decErr := base64.StdEncoding.DecodeString(img.Base64Data)
			if decErr != nil {
				return fmt.Errorf("seed attachments: decode image %s: %w", img.OriginalName, decErr)
			}
			if writeErr := safeio.WriteFile(imgPath, imgBytes, 0o644); writeErr != nil {
				return fmt.Errorf("seed attachments: write image: %w", writeErr)
			}
			imageAtts = append(imageAtts, ImageAttachment{
				ID:           img.ID,
				OriginalName: img.OriginalName,
				MediaType:    img.MediaType,
				Base64Data:   img.Base64Data,
				ThumbnailB64: img.ThumbnailB64,
				FilePath:     imgPath,
				SizeBytes:    img.SizeBytes,
			})
		}
	}

	infos, _, err := m.appendPendingAttachments(sessionID, sess, docs, imageAtts)
	if err != nil {
		// The image files were written but nothing references them (the
		// append lost the race or failed) — remove them or they orphan
		// until session deletion, mirroring attachImage's cleanup.
		for _, img := range imageAtts {
			if rmErr := os.Remove(img.FilePath); rmErr != nil && !os.IsNotExist(rmErr) {
				m.log().Debug("failed to remove unstageable seeded image file", "path", img.FilePath, "error", rmErr)
			}
		}
		return fmt.Errorf("seed attachments: %w", err)
	}

	m.emitAttachmentsChanged(sessionID, infos, nil)
	return nil
}

// FrozenAttachments is a scheduled task's frozen attachment set: documents
// with their converted markdown (self-contained — the conductor.Attachment
// carries everything the blackboard needs) and images as processed seeds
// (self-contained — the base64 carries everything a firing's re-staging
// needs). The save-time freeze produces it, the scheduled_tasks.params blob
// persists it, SeedSessionPendingAttachments consumes it at dispatch.
type FrozenAttachments struct {
	Docs   []conductor.Attachment
	Images []ImageSeed
}

// imageAttachmentToSeed maps a processed image to its frozen seed form.
func imageAttachmentToSeed(img ImageAttachment) ImageSeed {
	return ImageSeed{
		ID:           img.ID,
		OriginalName: img.OriginalName,
		MediaType:    img.MediaType,
		Base64Data:   img.Base64Data,
		ThumbnailB64: img.ThumbnailB64,
		SizeBytes:    img.SizeBytes,
	}
}

// FreezeScheduledTaskAttachments freezes a scheduled task's attachment set
// at task-save time. The merged frozen set is: retained (the update's
// existing frozen attachments to keep, verbatim), the origin session's
// pending snapshot (a read-only export — the pending lists are memory-only,
// so a non-resident session contributes nothing), and newPaths converted
// through the same pipelines as AttachFiles (documents via markitdown, with
// vision resolved per document against the origin session's active model;
// images via processImage). Entries are deduped by ID, retained first.
//
// Every merged image's processed bytes are (re-)written into destDir — the
// task-owned durable copy (config.ProjectScheduledDir), independent of any
// session's lifetime — and the directory is reconciled to exactly that set:
// files naming no merged image (dropped or orphaned) are removed. The
// dispatch itself re-stages from the params blob's self-contained seeds, so
// dir writes are best-effort (warned, never fatal).
//
// Per-file conversion failures ride the returned failures — partial success
// by design (the AttachFiles contract: a failed pick never blocks the
// others). The error path is reserved for a destDir that cannot be created.
func (m *Manager) FreezeScheduledTaskAttachments(ctx context.Context, retained FrozenAttachments, originSessionID string, newPaths []string, destDir string) (FrozenAttachments, []AttachmentFailure, error) {
	var origin *Session
	if originSessionID != "" {
		// Memory-only lookup: pending attachments are in-memory state; a
		// restored session has nothing staged, and resurrecting an
		// orchestrator just to read an empty list is the ghost-session
		// hazard sessionByID exists to avoid.
		origin, _ = m.sessionByID(originSessionID)
	}

	frozen := FrozenAttachments{
		Docs:   make([]conductor.Attachment, 0, len(retained.Docs)),
		Images: make([]ImageSeed, 0, len(retained.Images)),
	}
	held := make(map[string]bool, len(retained.Docs)+len(retained.Images)+len(newPaths))
	var failures []AttachmentFailure

	// Retained entries first: an update's kept attachments survive verbatim.
	for _, doc := range retained.Docs {
		if !held[doc.ID] {
			frozen.Docs = append(frozen.Docs, doc)
			held[doc.ID] = true
		}
	}
	for _, img := range retained.Images {
		if !held[img.ID] {
			frozen.Images = append(frozen.Images, img)
			held[img.ID] = true
		}
	}

	// The origin session's pending snapshot, exported read-only: documents
	// verbatim (self-contained), images as seeds (the in-memory processed
	// base64 — every staging producer sets it).
	if origin != nil {
		origin.mu.Lock()
		docs := make([]conductor.Attachment, len(origin.pendingAttachments))
		copy(docs, origin.pendingAttachments)
		images := make([]ImageAttachment, len(origin.pendingImageAttachments))
		copy(images, origin.pendingImageAttachments)
		origin.mu.Unlock()

		for _, doc := range docs {
			if !held[doc.ID] {
				frozen.Docs = append(frozen.Docs, doc)
				held[doc.ID] = true
			}
		}
		for _, img := range images {
			if !held[img.ID] {
				frozen.Images = append(frozen.Images, imageAttachmentToSeed(img))
				held[img.ID] = true
			}
		}
	}

	// New paths convert through the AttachFiles pipelines — images land in
	// destDir (the task-owned copy) instead of a session's images dir.
	if len(newPaths) > 0 {
		if err := safeio.MkdirAllRealWithin(m.agentDir, destDir, 0o755); err != nil {
			return FrozenAttachments{}, nil, fmt.Errorf("create scheduled attachments dir: %w", err)
		}
	}
	for _, path := range newPaths {
		ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(path), "."))
		if isImageFormat(ext) {
			imgAtt, err := m.prepareImageAttachment(path, destDir, "")
			if err != nil {
				failures = append(failures, AttachmentFailure{
					Path:  filepath.Base(path),
					Error: err.Error(),
				})
				continue
			}
			if !held[imgAtt.ID] {
				frozen.Images = append(frozen.Images, imageAttachmentToSeed(imgAtt))
				held[imgAtt.ID] = true
			}
			continue
		}
		doc, err := m.convertDocumentFile(ctx, path, m.resolveSessionVision(origin))
		if err != nil {
			failures = append(failures, AttachmentFailure{
				Path:  filepath.Base(path),
				Error: err.Error(),
			})
			continue
		}
		if !held[doc.ID] {
			frozen.Docs = append(frozen.Docs, doc)
			held[doc.ID] = true
		}
	}

	m.reconcileFrozenImageDir(frozen.Images, destDir)
	return frozen, failures, nil
}

// reconcileFrozenImageDir mirrors the merged image set into destDir: every
// merged image's processed bytes are (re-)written as {id}<ext> — idempotent,
// a retained image rewrites the same bytes a previous save wrote — and any
// entry naming no merged image (a dropped attachment, an orphaned write) is
// removed, so the dir always holds exactly the frozen set. Writes and
// removals are best-effort (warned): the dispatch re-stages from the params
// blob's seeds, never from here.
func (m *Manager) reconcileFrozenImageDir(images []ImageSeed, destDir string) {
	expected := make(map[string]bool, len(images))
	for _, img := range images {
		expected[img.ID+imageFileExtension(img.MediaType)] = true
	}

	if len(images) > 0 {
		if err := safeio.MkdirAllRealWithin(m.agentDir, destDir, 0o755); err != nil {
			m.log().Warn("failed to create scheduled attachments dir", "path", destDir, "error", err)
			return
		}
		for _, img := range images {
			m.writeFrozenImageBytes(img, destDir)
		}
	}

	entries, err := os.ReadDir(destDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			m.log().Warn("failed to read scheduled attachments dir", "path", destDir, "error", err)
		}
		return
	}
	for _, entry := range entries {
		if expected[entry.Name()] {
			continue
		}
		path := filepath.Join(destDir, entry.Name())
		if rmErr := os.RemoveAll(path); rmErr != nil && !os.IsNotExist(rmErr) {
			m.log().Warn("failed to remove dropped scheduled attachment file", "path", path, "error", rmErr)
		}
	}
}

// writeFrozenImageBytes persists one merged seed's processed bytes into
// destDir — the durable copy of a retained or origin-sourced image (new-path
// images were already written by prepareImageAttachment; the rewrite is
// idempotent).
func (m *Manager) writeFrozenImageBytes(seed ImageSeed, destDir string) {
	imgBytes, err := base64.StdEncoding.DecodeString(seed.Base64Data)
	if err != nil {
		m.log().Warn("failed to decode frozen image for the scheduled dir copy",
			"image", seed.OriginalName, "error", err)
		return
	}
	imgPath := filepath.Join(destDir, seed.ID+imageFileExtension(seed.MediaType))
	if err := safeio.WriteFile(imgPath, imgBytes, 0o644); err != nil {
		m.log().Warn("failed to write the scheduled dir image copy", "path", imgPath, "error", err)
	}
}

// restorePendingAttachments appends under sess.mu, then re-checks manager
// membership AFTER sess.mu is released (never under it: eviction takes
// m.mu → sess.mu — inverting the order could deadlock); on a mismatch the
// lazily restored session gets the snapshot (the held-IDs dedupe prevents
// double-staging in either settling order). The separated session parameter
// mirrors appendPendingAttachments so tests can drive the orphaned-handle
// race deterministically.
func (m *Manager) restorePendingAttachments(sessionID string, sess *Session, snap *PendingAttachmentSnapshot) error {
	for attempt := 0; ; attempt++ {
		sess.mu.Lock()
		held := pendingAttachmentIDs(sess)
		for _, doc := range snap.Docs {
			if !held[doc.ID] {
				sess.pendingAttachments = append(sess.pendingAttachments, doc)
				held[doc.ID] = true
			}
		}
		for _, img := range snap.Images {
			if !held[img.ID] {
				sess.pendingImageAttachments = append(sess.pendingImageAttachments, img)
				held[img.ID] = true
			}
		}
		sess.mu.Unlock()

		m.mu.RLock()
		live := m.sessions[sessionID] == sess
		m.mu.RUnlock()
		if live {
			return nil
		}
		if attempt > 0 {
			return errors.New("restore staged attachments: the session's workspace switched twice while restoring — the staged files were lost; re-attach them")
		}
		restored, err := m.getOrRestoreSession(sessionID)
		if err != nil {
			return fmt.Errorf("restore staged attachments across the workspace switch: %w", err)
		}
		if restored == nil {
			return fmt.Errorf("restore staged attachments: session %q not found", sessionID)
		}
		sess = restored
	}
}

// pendingAttachmentIDs returns the set of IDs currently staged on the
// session's pending lists (documents and images alike). Caller holds sess.mu.
func pendingAttachmentIDs(sess *Session) map[string]bool {
	ids := make(map[string]bool, len(sess.pendingAttachments)+len(sess.pendingImageAttachments))
	for _, doc := range sess.pendingAttachments {
		ids[doc.ID] = true
	}
	for _, img := range sess.pendingImageAttachments {
		ids[img.ID] = true
	}
	return ids
}

// appendPendingAttachments stages items on the session CURRENTLY registered
// under sessionID — never an orphaned in-memory object: the send-time
// workspace bind evicts the in-memory session mid-flow, and an append racing
// into that window would die with the evicted object. Membership is
// re-checked AFTER sess.mu is released (see restorePendingAttachments for
// the lock order) and the append re-staged on the lazily restored session on
// a mismatch. Returns the infos captured under the append's critical section
// plus the LIVE session, so callers derive UI feedback from what actually
// holds the items.
func (m *Manager) appendPendingAttachments(sessionID string, sess *Session, docs []conductor.Attachment, images []ImageAttachment) ([]AttachmentInfo, *Session, error) {
	for attempt := 0; ; attempt++ {
		var infos []AttachmentInfo
		sess.mu.Lock()
		// Dedupe against what the session already holds: when the re-stage
		// path runs, the bind's snapshot may have carried these very items
		// onto the restored session first (RestorePendingAttachments skips
		// them symmetrically) — either settling order must stage once.
		held := pendingAttachmentIDs(sess)
		for _, doc := range docs {
			if !held[doc.ID] {
				sess.pendingAttachments = append(sess.pendingAttachments, doc)
				held[doc.ID] = true
			}
		}
		for _, img := range images {
			if !held[img.ID] {
				sess.pendingImageAttachments = append(sess.pendingImageAttachments, img)
				held[img.ID] = true
			}
		}
		infos = combinedAttachmentInfos(sess.pendingAttachments, sess.pendingImageAttachments)
		sess.mu.Unlock()

		// Re-validate after releasing sess.mu: if the session was evicted
		// after our append, the bind's snapshot either captured it (taken
		// under sess.mu after our append) or missed it — the latter case
		// re-stages below.
		m.mu.RLock()
		live := m.sessions[sessionID] == sess
		m.mu.RUnlock()
		if live {
			return infos, sess, nil
		}
		if attempt > 0 {
			return nil, nil, errors.New("stage attachments: the session's workspace switched twice while attaching — retry the attach")
		}
		restored, err := m.getOrRestoreSession(sessionID)
		if err != nil {
			return nil, nil, fmt.Errorf("stage attachments across the workspace switch: %w", err)
		}
		if restored == nil {
			return nil, nil, fmt.Errorf("stage attachments: session %q not found", sessionID)
		}
		sess = restored
	}
}

// EmitStagedAttachmentsLost reports a failed RestorePendingAttachments: the
// staged files did not survive the workspace switch, so the event carries the
// current (typically empty) pending list plus a per-file failure naming every
// snapshot item, letting the UI drop stale chips and the user re-attach.
func (m *Manager) EmitStagedAttachmentsLost(sessionID string, snap *PendingAttachmentSnapshot) {
	if snap.Empty() {
		return
	}
	infos, _ := m.GetSessionAttachments(sessionID)
	failures := make([]AttachmentFailure, 0, len(snap.Docs)+len(snap.Images))
	const reason = "could not be carried across the workspace switch — attach it again"
	for _, doc := range snap.Docs {
		failures = append(failures, AttachmentFailure{Path: doc.OriginalName, Error: reason})
	}
	for _, img := range snap.Images {
		failures = append(failures, AttachmentFailure{Path: img.OriginalName, Error: reason})
	}
	m.emitAttachmentsChanged(sessionID, infos, failures)
}

// emitAttachmentsChanged is the single emit point for "attachments:changed"
// so the payload shape stays consistent across attach/remove/send-clear.
func (m *Manager) emitAttachmentsChanged(sessionID string, attachments []AttachmentInfo, failures []AttachmentFailure) {
	m.emitFunc(Event{
		SessionID: sessionID,
		Type:      "attachments:changed",
		Data: AttachmentsChangedData{
			Attachments: attachments,
			Failed:      failures,
		},
	})
}

// converterOrInit lazily creates the markitdown converter (manager logger +
// attachmentConvertTimeout); a missing binary yields a wrapped error.
func (m *Manager) converterOrInit() (*markitdown.Converter, error) {
	m.converterMu.Lock()
	defer m.converterMu.Unlock()
	if m.converter != nil {
		return m.converter, nil
	}
	// The venv interpreter is re-resolved on every init attempt: the
	// tool-manager may not have finished installing markitdown yet.
	c, err := markitdown.NewConverter(markitdown.Options{
		Logger:     m.log(),
		Timeout:    attachmentConvertTimeout,
		PythonPath: m.markitdownPythonPath(),
	})
	if err != nil {
		return nil, fmt.Errorf("init markitdown converter: %w", err)
	}
	m.converter = c
	return c, nil
}

// convertDocumentFile converts one document file into its staged
// conductor.Attachment form — the shared conversion core of AttachFiles and
// the scheduled-task freeze: the extension/IsSupported gate, the stat, the
// lazy markitdown converter init, and the conversion itself. vision is the
// PER-DOCUMENT resolution (AttachFiles resolves it against the session's
// currently active model; the freeze resolves against the origin session's;
// nil converts plainly). The error text is the per-file failure message.
func (m *Manager) convertDocumentFile(ctx context.Context, path string, vision *markitdown.VisionOptions) (conductor.Attachment, error) {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(path), "."))

	if !markitdown.IsSupported(path) {
		return conductor.Attachment{}, errors.New("unsupported file format")
	}

	info, statErr := os.Stat(path)
	if statErr != nil {
		return conductor.Attachment{}, fmt.Errorf("cannot access: %w", statErr)
	}

	converter, convInitErr := m.converterOrInit()
	if convInitErr != nil {
		return conductor.Attachment{}, fmt.Errorf("init converter: %w", convInitErr)
	}

	markdown, convErr := converter.ConvertWithVision(ctx, path, vision)
	if convErr != nil {
		return conductor.Attachment{}, fmt.Errorf("convert: %w", convErr)
	}

	return conductor.Attachment{
		ID:              uuid.NewString(),
		OriginalName:    filepath.Base(path),
		OriginalPath:    path,
		Format:          ext,
		SizeBytes:       info.Size(),
		MarkdownContent: markdown,
		AttachedAt:      time.Now(),
	}, nil
}

// AttachFiles converts each supported file via markitdown and stages the
// result on the session (flushed into the blackboard at the next SendMessage).
// An "attachments:changed" event is emitted after each success and once at
// the end carrying per-file failures; file-level failures ride the event
// payload, NOT the error, so partial success keeps the attached files.
func (m *Manager) AttachFiles(ctx context.Context, sessionID string, paths []string) ([]AttachmentInfo, error) {
	session, err := m.getOrRestoreSession(sessionID)
	if err != nil {
		return nil, fmt.Errorf("attach files: %w", err)
	}
	if session == nil {
		return nil, fmt.Errorf("attach files: session %q not found", sessionID)
	}

	imagesDir := config.SessionImagesDir(m.agentDir, session.ProjectID, sessionID)
	var failures []AttachmentFailure

	for _, path := range paths {
		ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(path), "."))

		// Image path: stage as an ImageAttachment — images go to the LLM as
		// image content blocks, not markdown context.
		if isImageFormat(ext) {
			if err := m.attachImage(session, sessionID, path, imagesDir, ""); err != nil {
				failures = append(failures, AttachmentFailure{
					Path:  filepath.Base(path),
					Error: err.Error(),
				})
			}
			continue
		}

		// Document path: convert via markitdown, stage as conductor.Attachment.
		// Per-document vision resolution against the session's CURRENTLY active
		// model (a mid-session switch applies to the next document).
		att, convErr := m.convertDocumentFile(ctx, path, m.resolveSessionVision(session))
		if convErr != nil {
			failures = append(failures, AttachmentFailure{
				Path:  filepath.Base(path),
				Error: convErr.Error(),
			})
			continue
		}

		infos, live, stageErr := m.appendPendingAttachments(sessionID, session, []conductor.Attachment{att}, nil)
		if stageErr != nil {
			// The append lost the workspace-switch race twice (or could not
			// re-stage): per-file failure, not a silent drop.
			failures = append(failures, AttachmentFailure{
				Path:  filepath.Base(path),
				Error: stageErr.Error(),
			})
			continue
		}
		session = live

		// Emit after each conversion so chips appear one-by-one, not all at
		// once after a long batch.
		m.emitAttachmentsChanged(sessionID, infos, nil)
	}

	// Final event carries the full current pending list (authoritative
	// memory-only read shared with the return: the loop may have re-staged a
	// racing append onto a restored session, so the local reference may be
	// stale).
	result, err := m.GetSessionAttachments(sessionID)
	if err != nil {
		return nil, fmt.Errorf("list staged attachments: %w", err)
	}
	if len(failures) > 0 {
		m.emitAttachmentsChanged(sessionID, result, failures)
	}
	return result, nil
}

// prepareImageAttachment processes one image file — processImage (decode,
// optional resize, JPEG re-encode, thumbnail) plus a write of the processed
// bytes into imagesDir as {uuid}<ext> — and returns the UNSTAGED
// ImageAttachment. The shared conversion core of attachImage and the
// scheduled-task freeze: callers stage or freeze the result themselves.
//
// The images directory is a fixed, prompt-disclosed path under the session
// dir (or the scheduled-task dir on the freeze path), and both writes stay
// inside the agent tree: MkdirAllRealWithin (the agent dir is the boundary)
// only creates real directories and REFUSES a pre-existing link resolving
// outside ~/.c0wrk (review finding #48) — links inside the tree and a
// symlinked agent dir stay operator intent; safeio.WriteFile opens the
// final component O_NOFOLLOW (os.WriteFile would follow a symlink at
// imgPath and truncate its target; on Windows the final symlink is still
// resolved, tempered by symlink creation requiring elevated/dev-mode
// rights).
func (m *Manager) prepareImageAttachment(path, imagesDir, displayName string) (ImageAttachment, error) {
	base64Data, mediaType, thumbURI, sizeBytes, err := processImage(path)
	if err != nil {
		return ImageAttachment{}, err
	}

	if err := safeio.MkdirAllRealWithin(m.agentDir, imagesDir, 0o755); err != nil {
		return ImageAttachment{}, fmt.Errorf("create images dir: %w", err)
	}

	imgID := uuid.NewString()
	imgPath := filepath.Join(imagesDir, imgID+imageFileExtension(mediaType))

	// Decode the processed base64 for on-disk persistence: the file is the
	// source of truth for restart reconstruction; in-memory Base64Data lives
	// only until the next SendMessage snapshots it.
	imgBytes, err := base64.StdEncoding.DecodeString(base64Data)
	if err != nil {
		return ImageAttachment{}, fmt.Errorf("decode processed image: %w", err)
	}
	if err := safeio.WriteFile(imgPath, imgBytes, 0o644); err != nil {
		return ImageAttachment{}, fmt.Errorf("write image: %w", err)
	}

	name := displayName
	if name == "" {
		name = filepath.Base(path)
	}

	return ImageAttachment{
		ID:           imgID,
		OriginalName: name,
		MediaType:    mediaType,
		Base64Data:   base64Data,
		ThumbnailB64: thumbURI,
		FilePath:     imgPath,
		SizeBytes:    sizeBytes,
	}, nil
}

// attachImage processes a single image (decode, optional resize, JPEG
// re-encode, thumbnail), saves it to the session's images directory as
// {uuid}.jpg, and stages it as an ImageAttachment. The error is surfaced by
// the caller as a per-file failure, not a method-level error, so partial
// success is preserved.
//
// displayName overrides OriginalName when non-empty (the clipboard paste
// path's "c0wrk-clip-*" temp file); empty falls back to filepath.Base(path).
func (m *Manager) attachImage(session *Session, sessionID, path, imagesDir, displayName string) error {
	imgAtt, err := m.prepareImageAttachment(path, imagesDir, displayName)
	if err != nil {
		return err
	}

	infos, _, stageErr := m.appendPendingAttachments(sessionID, session, nil, []ImageAttachment{imgAtt})
	if stageErr != nil {
		// The file was already written; with staging failed nothing
		// references it — remove it or it orphans until session deletion.
		if rmErr := os.Remove(imgAtt.FilePath); rmErr != nil && !os.IsNotExist(rmErr) {
			m.log().Debug("failed to remove unstageable image file", "path", imgAtt.FilePath, "error", rmErr)
		}
		return stageErr
	}

	m.emitAttachmentsChanged(sessionID, infos, nil)
	return nil
}

// RemovePendingAttachment removes a staged attachment by ID (already-flushed
// attachments are untouched); nil when the ID is not staged. Emits
// "attachments:changed" with the remaining list.
func (m *Manager) RemovePendingAttachment(sessionID, attachmentID string) error {
	session, err := m.getOrRestoreSession(sessionID)
	if err != nil {
		return fmt.Errorf("remove attachment: %w", err)
	}
	if session == nil {
		return fmt.Errorf("remove attachment: session %q not found", sessionID)
	}

	var removedImagePath string

	session.mu.Lock()
	found := false
	for i, a := range session.pendingAttachments {
		if a.ID == attachmentID {
			session.pendingAttachments = append(session.pendingAttachments[:i], session.pendingAttachments[i+1:]...)
			found = true
			break
		}
	}
	// Removing a pending image also deletes its on-disk copy (only pending
	// images have one; already-sent images are reconstructed from DB metadata).
	if !found {
		for i, img := range session.pendingImageAttachments {
			if img.ID == attachmentID {
				session.pendingImageAttachments = append(session.pendingImageAttachments[:i], session.pendingImageAttachments[i+1:]...)
				removedImagePath = img.FilePath
				found = true
				break
			}
		}
	}
	remaining := combinedAttachmentInfos(session.pendingAttachments, session.pendingImageAttachments)
	session.mu.Unlock()

	if !found {
		return nil
	}

	if removedImagePath != "" {
		if rmErr := os.Remove(removedImagePath); rmErr != nil && !os.IsNotExist(rmErr) {
			m.log().Debug("failed to remove staged image file", "path", removedImagePath, "error", rmErr)
		}
	}

	m.emitAttachmentsChanged(sessionID, remaining, nil)
	return nil
}

// GetSessionAttachments returns a defensive metadata-only copy of the staged
// attachments for UI chips. MEMORY-ONLY lookup (sessionByID, no lazy
// restore): the chips effect re-fires on EVERY session switch, and restoring
// there would build an orchestrator and open handles nobody closes for a
// session that by definition has nothing staged (staging is in-memory).
func (m *Manager) GetSessionAttachments(sessionID string) ([]AttachmentInfo, error) {
	session, ok := m.sessionByID(sessionID)
	if !ok || session == nil {
		return []AttachmentInfo{}, nil
	}

	session.mu.Lock()
	defer session.mu.Unlock()
	return combinedAttachmentInfos(session.pendingAttachments, session.pendingImageAttachments), nil
}

// PendingImageAttachments returns a defensive copy of the staged images with
// the full data (FilePath/MediaType) needed to persist thumbnail + path in
// ChatMessage.Metadata; read before SendMessage clears the list.
func (m *Manager) PendingImageAttachments(sessionID string) ([]ImageAttachment, error) {
	session, err := m.getOrRestoreSession(sessionID)
	if err != nil {
		return nil, fmt.Errorf("get image attachments: %w", err)
	}
	if session == nil {
		return nil, fmt.Errorf("get image attachments: session %q not found", sessionID)
	}

	session.mu.Lock()
	defer session.mu.Unlock()
	out := make([]ImageAttachment, len(session.pendingImageAttachments))
	copy(out, session.pendingImageAttachments)
	return out, nil
}

// ForkSessionImages copies the source session's externalized step images
// (tool-*.*) into the fork's images dir. Persisted step references are
// basenames resolved against the OWNING session's dir, so without this copy
// every forked step image would degrade to a placeholder the moment the
// source session (and its dir) is deleted. Attachment images are NOT copied:
// user-message metadata stores their absolute source paths — pre-existing
// fork behavior, unchanged. A symlinked source entry is never followed: the
// DirEntry check skips it with a warning, and the copy itself reads
// kernel-side no-follow (safeio.ReadFileNoFollow) — the Lstat-then-read
// pattern would leave a window where a link swapped in after the listing is
// dereferenced — so its target's bytes never enter the fork's store as a
// regular file the restore would re-encode; a skipped entry's forked
// reference degrades to a placeholder. Called by the FrontendAPI fork flows
// right after the store fork committed; a returned error degrades to
// per-image placeholders on restore (restore never fails), so callers log
// it, they do not roll the fork back.
func (m *Manager) ForkSessionImages(projectID, srcSessionID, dstSessionID string) error {
	srcDir := config.SessionImagesDir(m.agentDir, projectID, srcSessionID)
	dstDir := config.SessionImagesDir(m.agentDir, projectID, dstSessionID)

	entries, err := os.ReadDir(srcDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil // source never externalized an image — nothing to copy
		}
		return fmt.Errorf("read source images dir: %w", err)
	}

	copied := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "tool-") {
			continue
		}
		// Never follow a symlink: its TARGET's bytes would land in the
		// fork's store as a regular file the restore happily re-encodes
		// into the model context. The DirEntry check (ReadDir reports
		// Lstat-typed info) gives the skip-with-Warn semantics; the read
		// itself is kernel-side no-follow (ReadFileNoFollow), so a link
		// swapped in after the listing is refused too, not dereferenced.
		if entry.Type()&os.ModeSymlink != 0 {
			m.log().Warn("fork: source step image is a symlink; not followed",
				"source_session", srcSessionID, "name", entry.Name())
			continue
		}
		data, err := safeio.ReadFileNoFollow(filepath.Join(srcDir, entry.Name()))
		if err != nil {
			return fmt.Errorf("read source image %s: %w", entry.Name(), err)
		}
		if err := safeio.MkdirAllRealWithin(m.agentDir, dstDir, 0o755); err != nil {
			return fmt.Errorf("create fork images dir: %w", err)
		}
		if err := safeio.WriteFile(filepath.Join(dstDir, entry.Name()), data, 0o644); err != nil {
			return fmt.Errorf("write fork image %s: %w", entry.Name(), err)
		}
		copied++
	}
	if copied > 0 {
		m.log().Debug("fork: copied step images", "source", srcSessionID, "fork", dstSessionID, "count", copied)
	}
	return nil
}
