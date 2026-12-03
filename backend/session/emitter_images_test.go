package session

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/fl1nt/llm"
)

// smallPNGBytes encodes a real 3×3 PNG through the standard library.
func smallPNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 3, 3))
	for x := 0; x < 3; x++ {
		for y := 0; y < 3; y++ {
			img.Set(x, y, color.RGBA{R: 200, G: 10, B: 10, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode PNG: %v", err)
	}
	return buf.Bytes()
}

// oversizedPNGHeader crafts a PNG whose IHDR declares beyond-cap dimensions
// without carrying any pixel data: image.DecodeConfig (header-only parse)
// succeeds on it, while a full image.Decode of a REAL file with these
// dimensions would allocate a ~300 MB pixel buffer. This is exactly the
// crafted-tiny-file-with-huge-header shape the maxDecodedPixels pre-decode
// guard exists for.
func oversizedPNGHeader(t *testing.T, width, height uint32) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) // signature

	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], width)
	binary.BigEndian.PutUint32(ihdr[4:8], height)
	ihdr[8] = 8  // bit depth
	ihdr[9] = 2  // color type: truecolor RGB
	ihdr[10] = 0 // compression
	ihdr[11] = 0 // filter
	ihdr[12] = 0 // interlace

	chunk := make([]byte, 0, 4+4+len(ihdr)+4)
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(ihdr)))
	chunk = append(chunk, lenBuf[:]...)
	chunk = append(chunk, []byte("IHDR")...)
	chunk = append(chunk, ihdr...)
	var crcBuf [4]byte
	binary.BigEndian.PutUint32(crcBuf[:], crc32.ChecksumIEEE(chunk[4:]))
	chunk = append(chunk, crcBuf[:]...)
	buf.Write(chunk)
	return buf.Bytes()
}

// TestToolResultImageThumbs_ThumbnailRendered covers the happy path: a real
// image block yields dimensions and a JPEG data-URI thumbnail.
func TestToolResultImageThumbs_ThumbnailRendered(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString(smallPNGBytes(t))
	out := toolResultImageThumbs([]llm.ContentBlock{
		{Type: "image", MediaType: "image/png", ImageB64: b64},
	})
	if len(out) != 1 {
		t.Fatalf("got %d payloads, want 1", len(out))
	}
	if out[0].Width != 3 || out[0].Height != 3 {
		t.Errorf("dims = %dx%d, want 3x3", out[0].Width, out[0].Height)
	}
	if !strings.HasPrefix(out[0].Thumbnail, "data:image/jpeg;base64,") {
		t.Errorf("thumbnail = %q, want a JPEG data URI", out[0].Thumbnail)
	}
}

// TestToolResultImageThumbs_OversizedHeaderNoDecode is the OOM regression
// guard: an untrusted (e.g. MCP-provided) block whose HEADER declares
// beyond-cap dimensions must NOT reach the full decode — image.Decode
// allocates the declared W×H buffer from the header alone, so a crafted tiny
// payload could otherwise balloon the emitter into an OOM. The payload keeps
// its dimensions (header truth, no pixel buffer) and degrades to an empty
// thumbnail — the same shape as an undecodable block.
func TestToolResultImageThumbs_OversizedHeaderNoDecode(t *testing.T) {
	// 10000×10000 = 100M pixels > maxDecodedPixels (8000×8000 = 64M).
	b64 := base64.StdEncoding.EncodeToString(oversizedPNGHeader(t, 10000, 10000))
	out := toolResultImageThumbs([]llm.ContentBlock{
		{Type: "image", MediaType: "image/png", ImageB64: b64},
	})
	if len(out) != 1 {
		t.Fatalf("got %d payloads, want 1 (a bad block never drops the payload)", len(out))
	}
	if out[0].Width != 10000 || out[0].Height != 10000 {
		t.Errorf("dims = %dx%d, want the declared 10000x10000", out[0].Width, out[0].Height)
	}
	if out[0].Thumbnail != "" {
		t.Errorf("beyond-cap block must degrade to an empty thumbnail, got %d bytes", len(out[0].Thumbnail))
	}
}

// A planted link resolving outside the containment root must abort the store
// creation: step-image externalization is bound by MkdirAllRealWithin exactly
// like the attachment path, so a symlinked images dir can never divert
// persisted tool images outside the agent tree.
func TestExternalizeStepImages_PlantedLinkOutsideRootRefused(t *testing.T) {
	agentDir := t.TempDir()
	imagesDir := config.SessionImagesDir(agentDir, "proj", "sess-1")
	if err := os.MkdirAll(filepath.Dir(imagesDir), 0o755); err != nil {
		t.Fatalf("create session tree: %v", err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, imagesDir); err != nil {
		t.Fatalf("plant link: %v", err)
	}

	b64 := base64.StdEncoding.EncodeToString(smallPNGBytes(t))
	_, err := externalizeStepImages(
		[]llm.ContentBlock{{Type: "image", MediaType: "image/png", ImageB64: b64}},
		agentDir, imagesDir)
	if err == nil {
		t.Fatal("expected the planted link to be refused, got a successful externalization")
	}
	if !strings.Contains(err.Error(), "create images dir") {
		t.Errorf("error = %v, want the store-creation failure", err)
	}
}

// TestToolResultImageThumbs_U32OverflowHeaderNoDecode pins the overflow
// regression: PNG header dims are uint32, and the int64 product of two
// near-2^32 dims wraps NEGATIVE — which would pass a signed pixel bound and
// drive image.Decode into the stdlib's negative-rectangle panic (an
// unrecovered panic in the session goroutine kills the whole app). The bound
// compares in uint64, so an overflowing header can never reach the decode;
// for the extreme 2^32-1 shape png.DecodeConfig itself refuses the absurd
// size outright, and the block fully degrades (0×0 + empty thumbnail) —
// the payload must never panic nor produce a thumbnail.
func TestToolResultImageThumbs_U32OverflowHeaderNoDecode(t *testing.T) {
	const u32max = uint32(4294967295)
	b64 := base64.StdEncoding.EncodeToString(oversizedPNGHeader(t, u32max, u32max))
	out := toolResultImageThumbs([]llm.ContentBlock{
		{Type: "image", MediaType: "image/png", ImageB64: b64},
	})
	if len(out) != 1 {
		t.Fatalf("got %d payloads, want 1 (a bad block never drops the payload)", len(out))
	}
	if out[0].Width != 0 || out[0].Height != 0 {
		t.Errorf("dims = %dx%d, want 0x0 (DecodeConfig refuses the absurd header)", out[0].Width, out[0].Height)
	}
	if out[0].Thumbnail != "" {
		t.Error("overflowing-header block must degrade to an empty thumbnail")
	}
}
