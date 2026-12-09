package markitdown

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestManagedMarkitdownLimits runs the pinned wheel's CLI and the actual
// attachment driver, without requiring the default Go suite to install Python.
func TestManagedMarkitdownLimits(t *testing.T) {
	python := os.Getenv("C0WRK_MARKITDOWN_TEST_PYTHON")
	if python == "" {
		t.Skip("set C0WRK_MARKITDOWN_TEST_PYTHON to the pinned MarkItDown venv interpreter")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	dir := t.TempDir()
	docx := filepath.Join(dir, "document.docx")
	pdf := filepath.Join(dir, "document.pdf")
	setup := `from importlib.metadata import version
import sys
from zipfile import ZipFile
assert version("markitdown") == "0.1.10", version("markitdown")
with ZipFile(sys.argv[1], "w") as f:
    f.writestr("[Content_Types].xml", '<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>')
    f.writestr("_rels/.rels", '<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/></Relationships>')
    f.writestr("word/document.xml", '<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>hello</w:t></w:r></w:p></w:body></w:document>')
with open(sys.argv[2], "wb") as f:
    f.write(b"%PDF-1.4\n% local test document\n")
`
	if out, err := exec.CommandContext(ctx, python, "-I", "-c", setup, docx, pdf).CombinedOutput(); err != nil {
		t.Fatalf("creating MarkItDown fixtures: %v: %s", err, out)
	}

	// Lower only the default factories, so ordinary tiny fixtures exercise
	// upstream enforcement without large test files or parser workloads.
	const lowerDefaults = `import markitdown._markitdown as impl
archive_limits, pdf_limits = impl.ArchiveLimits, impl.PdfLimits
impl.ArchiveLimits = lambda: archive_limits(max_entries=1)
impl.PdfLimits = lambda: pdf_limits(max_input_bytes=16)
`
	const cli = `import runpy
sys.argv[0] = "markitdown"
runpy.run_module("markitdown", run_name="__main__")
`
	for _, runner := range []struct{ name, script string }{
		{"cli", "import sys\n" + cli},
		{"attachment-driver", visionDriverScript},
	} {
		for _, tc := range []struct{ name, path, diagnostic string }{
			{"archive", docx, "Archive entry count limit exceeded"},
			{"pdf", pdf, "PDF input byte limit exceeded"},
		} {
			t.Run(runner.name+"/"+tc.name, func(t *testing.T) {
				cmd := exec.CommandContext(ctx, python, "-I", "-c", lowerDefaults+runner.script, tc.path)
				cmd.Env = append(cmd.Environ(),
					visionEnvAPIKey+"=unused", visionEnvBaseURL+"=http://127.0.0.1:1", visionEnvModel+"=unused",
					"OPENBLAS_NUM_THREADS=1", "OMP_NUM_THREADS=1")
				out, err := cmd.CombinedOutput()
				if err == nil || !strings.Contains(string(out), tc.diagnostic) {
					t.Errorf("conversion returned %v, output %q; want rejection with %q", err, out, tc.diagnostic)
				}
			})
		}
	}
}
