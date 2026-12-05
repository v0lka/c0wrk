package sessionexport

import "fmt"

// MaxWarningsPerClass bounds one warning class: at most this many verbatim
// lines survive per class, everything past the cap collapses into a single
// "... and N more <class> warnings suppressed" summary line. Every warning
// source here is driven by archive bytes — entry names and rows are
// attacker-controlled, so the number of warnable observations scales with
// the input (one per unknown entry up to MaxEntries, one per unknown
// message role up to the row cap) — while every consumer (the inspect /
// import RPC payloads and SessionImportDialog's one-<p>-per-item list)
// expects a short slice. The cap keeps the whole warning channel O(cap)
// regardless of the archive.
const MaxWarningsPerClass = 50

// WarningCollector accumulates non-fatal observations under per-class caps.
// A class is a coarse label for one warnable condition ("unknown entry",
// "unknown message role", ...); it appears verbatim only in the summary
// line, never prefixing the kept messages.
type WarningCollector struct {
	kept       map[string]int // verbatim lines kept per class
	suppressed map[string]int // lines dropped per class past the cap
	order      []string       // first-seen class order (stable summary order)
	lines      []string       // the kept verbatim lines, in arrival order
}

// NewWarningCollector returns an empty collector.
func NewWarningCollector() *WarningCollector {
	return &WarningCollector{
		kept:       make(map[string]int),
		suppressed: make(map[string]int),
	}
}

// Add records one warning under its class. The first MaxWarningsPerClass
// messages per class are kept verbatim; further ones only bump the class's
// suppressed count, so a crafted archive that maximizes warnable rows
// cannot grow the collector past the cap.
func (w *WarningCollector) Add(class, msg string) {
	if w.kept[class] == 0 && w.suppressed[class] == 0 {
		w.order = append(w.order, class)
	}
	if w.kept[class] < MaxWarningsPerClass {
		w.kept[class]++
		w.lines = append(w.lines, msg)
		return
	}
	w.suppressed[class]++
}

// Slice returns the collected warnings: the kept verbatim lines in arrival
// order, followed by one "... and N more <class> warnings suppressed"
// summary per class that hit the cap. Nil when nothing was collected; the
// slice is freshly allocated, so callers may append to it.
func (w *WarningCollector) Slice() []string {
	if len(w.lines) == 0 {
		return nil
	}
	out := make([]string, len(w.lines), len(w.lines)+len(w.order))
	copy(out, w.lines)
	for _, class := range w.order {
		if n := w.suppressed[class]; n > 0 {
			out = append(out, fmt.Sprintf("... and %d more %s warnings suppressed", n, class))
		}
	}
	return out
}
