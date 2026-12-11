package main

import (
	"fmt"
	"regexp"
	"sync"
	"unicode/utf8"
)

const (
	defaultStreamCapBytes = 256 * 1024
	headRatioPercent      = 40
)

var ansiEscapeRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)

// boundedStream is a concurrency-safe io.Writer that bounds memory usage by
// keeping a fixed head window and a rolling tail ring buffer.
type boundedStream struct {
	mu        sync.Mutex
	headCap   int
	tailCap   int
	head      []byte
	tail      []byte
	tailStart int
	tailLen   int
	total     int64
	overflow  bool
}

func newBoundedStream(maxBytes int) *boundedStream {
	if maxBytes < 2048 {
		maxBytes = 2048
	}
	headCap := maxBytes * headRatioPercent / 100
	tailCap := maxBytes - headCap
	return &boundedStream{
		headCap: headCap,
		tailCap: tailCap,
		head:    make([]byte, 0, minInt(headCap, 4096)),
		tail:    make([]byte, tailCap),
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func (b *boundedStream) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	n := len(p)
	b.total += int64(n)

	rem := p
	if !b.overflow && len(b.head) < b.headCap {
		need := b.headCap - len(b.head)
		if len(rem) <= need {
			b.head = append(b.head, rem...)
			return n, nil
		}
		b.head = append(b.head, rem[:need]...)
		rem = rem[need:]
	}

	if len(rem) > 0 {
		b.writeTail(rem)
	}
	return n, nil
}

func (b *boundedStream) writeTail(p []byte) {
	if b.tailCap == 0 {
		b.overflow = true
		return
	}
	if len(p) >= b.tailCap {
		if b.tailLen > 0 || len(p) > b.tailCap {
			b.overflow = true
		}
		copy(b.tail, p[len(p)-b.tailCap:])
		b.tailStart = 0
		b.tailLen = b.tailCap
		return
	}
	for _, ch := range p {
		if b.tailLen < b.tailCap {
			idx := (b.tailStart + b.tailLen) % b.tailCap
			b.tail[idx] = ch
			b.tailLen++
		} else {
			b.overflow = true
			b.tail[b.tailStart] = ch
			b.tailStart = (b.tailStart + 1) % b.tailCap
		}
	}
}

func (b *boundedStream) tailBytesLocked() []byte {
	if b.tailLen == 0 {
		return nil
	}
	out := make([]byte, b.tailLen)
	first := minInt(b.tailLen, b.tailCap-b.tailStart)
	copy(out, b.tail[b.tailStart:b.tailStart+first])
	if first < b.tailLen {
		copy(out[first:], b.tail[:b.tailLen-first])
	}
	return out
}

func (b *boundedStream) TotalBytes() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.total
}

// Render returns the captured output truncated to maxChars runes (preserving
// both head and tail when truncated), optionally stripping ANSI escape codes.
func (b *boundedStream) Render(maxChars int, stripANSI bool) string {
	b.mu.Lock()
	headCopy := append([]byte(nil), b.head...)
	tailCopy := b.tailBytesLocked()
	overflow := b.overflow
	total := b.total
	b.mu.Unlock()

	if !overflow {
		combined := make([]byte, 0, len(headCopy)+len(tailCopy))
		combined = append(combined, headCopy...)
		combined = append(combined, tailCopy...)
		s := string(combined)
		if stripANSI {
			s = stripANSIEscapes(s)
		}
		return truncateHeadTail(s, maxChars)
	}

	// Trim potentially split UTF-8 sequences at the head/tail cut boundaries.
	headStr := trimTrailingInvalidUTF8(headCopy)
	tailStr := trimLeadingInvalidUTF8(tailCopy)
	if stripANSI {
		headStr = stripANSIEscapes(headStr)
		tailStr = stripANSIEscapes(tailStr)
	}

	omittedBytes := total - int64(len(headCopy)+len(tailCopy))
	if omittedBytes < 0 {
		omittedBytes = 0
	}

	headRunes := []rune(headStr)
	tailRunes := []rune(tailStr)
	if len(headRunes)+len(tailRunes) <= maxChars {
		return fmt.Sprintf("%s\n...[truncated %d bytes omitted]...\n%s", headStr, omittedBytes, tailStr)
	}

	headLimit := maxChars * headRatioPercent / 100
	tailLimit := maxChars - headLimit
	if len(headRunes) > headLimit {
		headRunes = headRunes[:headLimit]
	}
	if len(tailRunes) > tailLimit {
		tailRunes = tailRunes[len(tailRunes)-tailLimit:]
	}
	return fmt.Sprintf("%s\n...[truncated %d bytes total, keeping head+tail]...\n%s", string(headRunes), total, string(tailRunes))
}

func stripANSIEscapes(s string) string {
	return ansiEscapeRe.ReplaceAllString(s, "")
}

func trimTrailingInvalidUTF8(b []byte) string {
	for len(b) > 0 && !utf8.Valid(b) {
		b = b[:len(b)-1]
	}
	return string(b)
}

func trimLeadingInvalidUTF8(b []byte) string {
	for len(b) > 0 && !utf8.Valid(b) {
		b = b[1:]
	}
	return string(b)
}

func truncateHeadTail(s string, limit int) string {
	if limit <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	headLimit := limit * headRatioPercent / 100
	tailLimit := limit - headLimit
	omitted := len(runes) - headLimit - tailLimit
	return fmt.Sprintf("%s\n...[truncated %d chars]...\n%s", string(runes[:headLimit]), omitted, string(runes[len(runes)-tailLimit:]))
}
