package ctxfiles

import (
	"fmt"
	"strconv"
	"strings"
)

// maxDiffCells bounds the line LCS table (old lines x new lines). Bound files
// are a few hundred lines at most; past this the caller sends the file whole.
const maxDiffCells = 4_000_000

// Diff renders the change from old to new as a short change list for a
// model, not a patch for a program. It is built so that moving something
// costs one line instead of a block of deletions and additions:
//
//   - whitespace-only differences (trailing spaces, runs of blank lines) are
//     ignored;
//   - markdown is split at headings and sections are matched by heading text,
//     so a whole section that moved is reported as one "moved section" line
//     and only the sections whose text changed get a line diff;
//   - within a section, a deleted line that reappears elsewhere is reported
//     once as "moved", anchored on the line it now follows.
//
// Every added or moved line names the line it now follows, so the change can
// be placed without line numbers. ok is false when no compact rendering is
// possible (the caller then sends the whole file).
func Diff(oldText, newText string) (string, bool) {
	oldLines := normalizeLines(oldText)
	newLines := normalizeLines(newText)
	if equalLines(oldLines, newLines) {
		return "(whitespace only)", true
	}
	oldSecs := splitSections(oldLines)
	newSecs := splitSections(newLines)

	var out []string
	oldByKey := map[string]section{}
	for _, s := range oldSecs {
		oldByKey[s.key] = s
	}
	newByKey := map[string]section{}
	for _, s := range newSecs {
		newByKey[s.key] = s
	}

	// Section order: the common sections in the order they keep; any common
	// section outside that longest common order has moved.
	var oldCommon, newCommon []string
	for _, s := range oldSecs {
		if _, ok := newByKey[s.key]; ok {
			oldCommon = append(oldCommon, s.key)
		}
	}
	for _, s := range newSecs {
		if _, ok := oldByKey[s.key]; ok {
			newCommon = append(newCommon, s.key)
		}
	}
	stay := map[string]bool{}
	pairs, ok := lcs(oldCommon, newCommon)
	if !ok {
		return "", false
	}
	for _, p := range pairs {
		stay[newCommon[p[1]]] = true
	}

	for _, s := range oldSecs {
		if _, ok := newByKey[s.key]; !ok {
			out = append(out, fmt.Sprintf("- section %s removed (%d lines)", quote(s.title()), len(s.lines)))
		}
	}
	prevHeading := ""
	for _, s := range newSecs {
		old, existed := oldByKey[s.key]
		switch {
		case !existed:
			out = append(out, fmt.Sprintf("+ section %s %s:", quote(s.title()), afterAnchor(prevHeading)))
			for _, l := range s.lines {
				if l != "" {
					out = append(out, "  "+l)
				}
			}
		default:
			if !stay[s.key] {
				out = append(out, fmt.Sprintf("moved section %s %s", quote(s.title()), afterAnchor(prevHeading)))
			}
			body, ok := lineDiff(old.lines, s.lines)
			if !ok {
				return "", false
			}
			if len(body) > 0 {
				if s.key != "" {
					out = append(out, s.title())
				}
				out = append(out, body...)
			}
		}
		if s.key != "" {
			prevHeading = s.title()
		}
	}
	if len(out) == 0 {
		return "(whitespace only)", true
	}
	return strings.Join(out, "\n"), true
}

type section struct {
	key     string // heading text (with a #n suffix when repeated); "" for the preamble
	heading string // the heading line as written
	lines   []string
}

func (s section) title() string {
	if s.heading == "" {
		return "(top of file)"
	}
	return s.heading
}

// splitSections cuts markdown at heading lines outside code fences. The
// preamble before the first heading is a section with an empty key. Text
// without headings is one section.
func splitSections(lines []string) []section {
	var secs []section
	cur := section{}
	seen := map[string]int{}
	inFence := false
	for _, l := range lines {
		trimmed := strings.TrimSpace(l)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
		}
		if !inFence && isHeading(l) {
			if cur.key != "" || len(cur.lines) > 0 {
				secs = append(secs, cur)
			}
			key := strings.TrimSpace(l)
			seen[key]++
			if n := seen[key]; n > 1 {
				key += "#" + strconv.Itoa(n)
			}
			cur = section{key: key, heading: l}
			continue
		}
		cur.lines = append(cur.lines, l)
	}
	if cur.key != "" || len(cur.lines) > 0 {
		secs = append(secs, cur)
	}
	return secs
}

func isHeading(l string) bool {
	if !strings.HasPrefix(l, "#") {
		return false
	}
	n := 0
	for n < len(l) && l[n] == '#' {
		n++
	}
	return n <= 6 && n < len(l) && l[n] == ' '
}

// lineDiff renders one section's line changes; nil means none.
func lineDiff(oldLines, newLines []string) ([]string, bool) {
	pairs, ok := lcs(oldLines, newLines)
	if !ok {
		return nil, false
	}
	keptOld := make([]bool, len(oldLines))
	keptNew := make([]bool, len(newLines))
	for _, p := range pairs {
		keptOld[p[0]] = true
		keptNew[p[1]] = true
	}

	// A deleted line whose exact text is added elsewhere moved.
	deleted := map[string]int{}
	for i, l := range oldLines {
		if !keptOld[i] && l != "" {
			deleted[l]++
		}
	}
	moved := make([]bool, len(newLines))
	movedText := map[string]int{}
	for j, l := range newLines {
		if !keptNew[j] && l != "" && deleted[l] > 0 {
			deleted[l]--
			moved[j] = true
			movedText[l]++
		}
	}

	var out []string
	for i, l := range oldLines {
		if keptOld[i] || l == "" {
			continue
		}
		if movedText[l] > 0 {
			movedText[l]--
			continue
		}
		out = append(out, "  - "+quote(l))
	}
	prev := ""
	lastWasAdd := false
	for j, l := range newLines {
		if l == "" {
			continue
		}
		switch {
		case keptNew[j]:
			lastWasAdd = false
		case moved[j]:
			out = append(out, "  moved "+quote(l)+" "+afterAnchor(prev))
			lastWasAdd = false
		default:
			if lastWasAdd {
				out = append(out, "  + "+quote(l))
			} else {
				out = append(out, "  + "+quote(l)+" "+afterAnchor(prev))
			}
			lastWasAdd = true
		}
		prev = l
	}
	return out, true
}

func afterAnchor(prev string) string {
	if prev == "" {
		return "(at the start)"
	}
	return "(after " + quote(prev) + ")"
}

func quote(s string) string { return strconv.Quote(s) }

// lcs returns index pairs of a longest common subsequence of a and b.
// ok is false when the table would exceed maxDiffCells.
func lcs(a, b []string) ([][2]int, bool) {
	n, m := len(a), len(b)
	if n == 0 || m == 0 {
		return nil, true
	}
	if n*m > maxDiffCells {
		return nil, false
	}
	// dp[i][j] = LCS length of a[i:], b[j:]
	dp := make([][]int32, n+1)
	for i := range dp {
		dp[i] = make([]int32, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	var pairs [][2]int
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case a[i] == b[j]:
			pairs = append(pairs, [2]int{i, j})
			i++
			j++
		case dp[i+1][j] >= dp[i][j+1]:
			i++
		default:
			j++
		}
	}
	return pairs, true
}

// normalizeLines drops trailing whitespace on each line, collapses runs of
// blank lines into one and trims blank lines at both ends.
func normalizeLines(text string) []string {
	raw := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(raw))
	blank := true
	for _, l := range raw {
		l = strings.TrimRight(l, " \t")
		if l == "" {
			if blank {
				continue
			}
			blank = true
		} else {
			blank = false
		}
		out = append(out, l)
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out
}

func equalLines(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
