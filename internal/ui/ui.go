// Package ui handles terminal input and output.
package ui

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
)

// ErrNotInteractive is returned when a prompt is needed but stdin is not a terminal.
var ErrNotInteractive = errors.New("confirmation needed but stdin is not a terminal; pass --yes to accept the defaults")

// UI is the terminal.
type UI struct {
	in          *bufio.Reader
	Out         io.Writer
	Interactive bool
	color       bool
}

// New returns a UI on stdin/stdout.
func New() *UI {
	return &UI{
		in:          bufio.NewReader(os.Stdin),
		Out:         os.Stdout,
		Interactive: isTerminal(os.Stdin),
		color:       isTerminal(os.Stdout) && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb",
	}
}

// Printf writes formatted output.
func (u *UI) Printf(format string, a ...any) { fmt.Fprintf(u.Out, format, a...) }

func (u *UI) paint(code, s string) string {
	if !u.color {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

func (u *UI) Bold(s string) string   { return u.paint("1", s) }
func (u *UI) Dim(s string) string    { return u.paint("2", s) }
func (u *UI) Red(s string) string    { return u.paint("31", s) }
func (u *UI) Green(s string) string  { return u.paint("32", s) }
func (u *UI) Yellow(s string) string { return u.paint("33", s) }
func (u *UI) Cyan(s string) string   { return u.paint("36", s) }

// Ask prints q and returns the trimmed answer.
func (u *UI) Ask(q string) (string, error) {
	if !u.Interactive {
		return "", ErrNotInteractive
	}
	fmt.Fprint(u.Out, q)
	line, err := u.in.ReadString('\n')
	if err != nil && line == "" {
		return "", errors.New("no answer (input closed); nothing was changed")
	}
	return strings.TrimSpace(line), nil
}

// Confirm asks a yes/no question that defaults to no.
func (u *UI) Confirm(q string) (bool, error) {
	a, err := u.Ask(q + " [y/N] ")
	if err != nil {
		return false, err
	}
	a = strings.ToLower(a)
	return a == "y" || a == "yes", nil
}

// HumanBytes formats a size with decimal units, matching Finder.
func HumanBytes(n int64) string {
	const unit = 1000
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "kMGTPE"[exp])
}

// ParseSelection parses "1,3-5", "all", "none" or "" (keep defaults) into
// sorted, 1-based indexes within [1, n].
func ParseSelection(s string, n int, defaults []int) ([]int, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	switch s {
	case "":
		return defaults, nil
	case "none", "0":
		return nil, nil
	case "all", "a", "*":
		out := make([]int, n)
		for i := range out {
			out[i] = i + 1
		}
		return out, nil
	}
	set := map[int]bool{}
	for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		lo, hi := part, part
		if i := strings.IndexByte(part, '-'); i > 0 {
			lo, hi = part[:i], part[i+1:]
		}
		a, err1 := strconv.Atoi(lo)
		b, err2 := strconv.Atoi(hi)
		if err1 != nil || err2 != nil || a < 1 || b > n || a > b {
			return nil, fmt.Errorf("invalid selection %q (choose numbers between 1 and %d)", part, n)
		}
		for i := a; i <= b; i++ {
			set[i] = true
		}
	}
	out := make([]int, 0, len(set))
	for i := range set {
		out = append(out, i)
	}
	sort.Ints(out)
	return out, nil
}

// FormatSelection renders indexes compactly ("1-3,5").
func FormatSelection(idx []int) string {
	if len(idx) == 0 {
		return "none"
	}
	var parts []string
	for i := 0; i < len(idx); {
		j := i
		for j+1 < len(idx) && idx[j+1] == idx[j]+1 {
			j++
		}
		if j > i {
			parts = append(parts, fmt.Sprintf("%d-%d", idx[i], idx[j]))
		} else {
			parts = append(parts, strconv.Itoa(idx[i]))
		}
		i = j + 1
	}
	return strings.Join(parts, ",")
}
