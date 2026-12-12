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
// model, not a patch for a program. It is built so that moving or renaming
// something costs one line instead of a block of deletions and additions:
//
//   - whitespace-only differences (trailing spaces, runs of blank lines) are
//     ignored;
//   - markdown is split at headings and sections are matched by heading text,
//     so a whole section that moved is reported as one "moved section" line
//     and only the sections whose text changed get a line diff;
//   - a section whose heading changed but whose body mostly did not is
//     matched by its body and reported as one "renamed section" line;
//   - a deleted line that reappears anywhere else, in its own section or
//     another, is reported once as "moved", anchored on the line it now
//     follows.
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

	// Match sections: by heading first, then an unmatched new section to the
	// unmatched old one whose body it shares most of (a renamed heading).
	match := make([]int, len(newSecs)) // new index -> old index, -1 = added
	renamed := make([]bool, len(newSecs))
	oldUsed := make([]bool, len(oldSecs))
	oldIdx := map[string]int{}
	for i, s := range oldSecs {
		oldIdx[s.key] = i
	}
	for j, s := range newSecs {
		match[j] = -1
		if i, ok := oldIdx[s.key]; ok {
			match[j] = i
			oldUsed[i] = true
		}
	}
	for j, s := range newSecs {
		if match[j] >= 0 || s.key == "" {
			continue
		}
		best, bestScore := -1, 0.5
		for i, o := range oldSecs {
			if oldUsed[i] || o.key == "" {
				continue
			}
			score, ok := similarity(o.lines, s.lines)
			if !ok {
				return "", false
			}
			if score >= bestScore {
				best, bestScore = i, score
			}
		}
		if best >= 0 {
			match[j], renamed[j] = best, true
			oldUsed[best] = true
		}
	}

	// Section order: matched sections that keep their relative order stay;
	// any other matched section moved.
	var oldOrder, newOrder []int
	for j := range newSecs {
		if match[j] >= 0 {
			newOrder = append(newOrder, match[j])
		}
	}
	for i := range oldSecs {
		if oldUsed[i] {
			oldOrder = append(oldOrder, i)
		}
	}
	stay := map[int]bool{}
	pairs, ok := lcsInts(oldOrder, newOrder)
	if !ok {
		return "", false
	}
	for _, p := range pairs {
		stay[newOrder[p[1]]] = true
	}

	// Line matching inside each matched section.
	keptOld := make([][]bool, len(oldSecs))
	keptNew := make([][]bool, len(newSecs))
	for j, s := range newSecs {
		keptNew[j] = make([]bool, len(s.lines))
		if match[j] < 0 {
			continue
		}
		i := match[j]
		keptOld[i] = make([]bool, len(oldSecs[i].lines))
		lp, ok := lcs(oldSecs[i].lines, s.lines)
		if !ok {
			return "", false
		}
		for _, p := range lp {
			keptOld[i][p[0]] = true
			keptNew[j][p[1]] = true
		}
	}

	// Moves across the whole file: a line deleted from a matched section and
	// added to a matched section (the same or another) moved.
	deleted := map[string]int{}
	for i, o := range oldSecs {
		if !oldUsed[i] {
			continue
		}
		for k, l := range o.lines {
			if !keptOld[i][k] && l != "" {
				deleted[l]++
			}
		}
	}
	moved := make([][]bool, len(newSecs))
	movedText := map[string]int{}
	for j, s := range newSecs {
		moved[j] = make([]bool, len(s.lines))
		if match[j] < 0 {
			continue
		}
		for k, l := range s.lines {
			if !keptNew[j][k] && l != "" && deleted[l] > 0 {
				deleted[l]--
				moved[j][k] = true
				movedText[l]++
			}
		}
	}

	var out []string
	for i, o := range oldSecs {
		if !oldUsed[i] {
			out = append(out, fmt.Sprintf("- section %s removed (%d lines)", quote(o.title()), len(o.lines)))
		}
	}
	prevHeading := ""
	for j, s := range newSecs {
		i := match[j]
		if i < 0 {
			out = append(out, fmt.Sprintf("+ section %s %s:", quote(s.title()), afterAnchor(prevHeading)))
			for _, l := range s.lines {
				if l != "" {
					out = append(out, "  "+l)
				}
			}
		} else {
			o := oldSecs[i]
			switch {
			case renamed[j] && !stay[i]:
				out = append(out, fmt.Sprintf("renamed section %s to %s and moved it %s", quote(o.title()), quote(s.title()), afterAnchor(prevHeading)))
			case renamed[j]:
				out = append(out, fmt.Sprintf("renamed section %s to %s", quote(o.title()), quote(s.title())))
			case !stay[i]:
				out = append(out, fmt.Sprintf("moved section %s %s", quote(s.title()), afterAnchor(prevHeading)))
			}
			body := renderLines(o.lines, keptOld[i], s.lines, keptNew[j], moved[j], movedText)
			if len(body) > 0 {
				if s.key != "" && !renamed[j] {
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

// similarity is the share of non-blank lines two section bodies have in
// common, in order: 2*LCS / (len a + len b).
func similarity(a, b []string) (float64, bool) {
	a, b = nonBlank(a), nonBlank(b)
	if len(a)+len(b) == 0 {
		return 0, true
	}
	p, ok := lcs(a, b)
	if !ok {
		return 0, false
	}
	return 2 * float64(len(p)) / float64(len(a)+len(b)), true
}

func nonBlank(lines []string) []string {
	var out []string
	for _, l := range lines {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

// renderLines renders one matched section's line changes; nil means none.
// A deleted line whose text moved elsewhere is left out here, since the
// moved line itself reports it (movedText is consumed across the file).
func renderLines(oldLines []string, keptOld []bool, newLines []string, keptNew, moved []bool, movedText map[string]int) []string {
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
	return out
}

func afterAnchor(prev string) string {
	if prev == "" {
		return "(at the start)"
	}
	return "(after " + quote(prev) + ")"
}

func quote(s string) string { return strconv.Quote(s) }

// lcsInts is lcs over section indexes.
func lcsInts(a, b []int) ([][2]int, bool) {
	as, bs := make([]string, len(a)), make([]string, len(b))
	for i, v := range a {
		as[i] = strconv.Itoa(v)
	}
	for i, v := range b {
		bs[i] = strconv.Itoa(v)
	}
	return lcs(as, bs)
}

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
