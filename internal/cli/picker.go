// File picker.go implements the zero-dependency line-oriented interactive TTY
// picker with pagination, substring filtering, single/multi-select parsing, and
// inline conflict rename prompts.

package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
)

// defaultPickerPageSize is the number of rows displayed per interactive picker page.
const defaultPickerPageSize = 20

// PickerItem represents a single selectable row in the interactive TTY picker.
type PickerItem struct {
	Name        string
	Description string
	Badge       string
	Meta        string
	Conflict    bool
}

// PickerSelection represents a chosen item and any inline conflict rename.
// Index is the 0-based index into the original items slice passed to RunPicker.
type PickerSelection struct {
	Index      int
	Item       PickerItem
	ChosenName string
}

// ConflictRenameFunc prompts the user for an alternate store name when a
// conflicting candidate is selected. It receives the picker's shared scanner so
// buffered stdin lines are not lost. Returning AbortError aborts the picker.
type ConflictRenameFunc func(item PickerItem, scanner *bufio.Scanner, stderr io.Writer) (string, error)

// PickerOptions configures RunPicker.
type PickerOptions struct {
	Title            string
	MultiSelect      bool
	PageSize         int
	OnConflictRename ConflictRenameFunc
}

// indexedItem pairs a filtered PickerItem with its original 0-based index.
type indexedItem struct {
	origIdx int
	item    PickerItem
}

// pickerState tracks the active filter, current page, and shared scanner for a
// RunPicker session.
type pickerState struct {
	stderr   io.Writer
	scanner  *bufio.Scanner
	items    []PickerItem
	opts     PickerOptions
	pageSize int
	filter   string
	page     int
}

// RunPicker presents a zero-dependency line-oriented numbered menu on stderr
// and reads user commands from stdin. It supports pagination (n/p; defaulting
// to 20 rows per page when opts.PageSize <= 0), single-select or multi-select
// (e.g. "2", "1,3-5", "a"), case-insensitive substring filtering ("/term", "/"
// to clear), clean abort ("q" or EOF -> "Aborted." on stderr and AbortError),
// and optional conflict rename prompts using the same bufio.Scanner.
//
// Displayed item numbers are 1-based over the currently filtered list, while
// each returned PickerSelection.Index is the 0-based index in items. An empty
// items slice returns (nil, nil) without prompting.
func RunPicker(
	stdin io.Reader,
	stderr io.Writer,
	items []PickerItem,
	opts PickerOptions,
) ([]PickerSelection, error) {
	if stdin == nil {
		stdin = strings.NewReader("")
	}

	return runPickerWithScanner(bufio.NewScanner(stdin), stderr, items, opts)
}

// runPickerWithScanner runs the interactive picker using a caller-owned
// bufio.Scanner so subsequent prompts in the same command do not lose buffered
// stdin lines.
func runPickerWithScanner(
	scanner *bufio.Scanner,
	stderr io.Writer,
	items []PickerItem,
	opts PickerOptions,
) ([]PickerSelection, error) {
	if len(items) == 0 {
		return nil, nil
	}

	if scanner == nil {
		scanner = bufio.NewScanner(strings.NewReader(""))
	}

	pageSize := opts.PageSize
	if pageSize <= 0 {
		pageSize = defaultPickerPageSize
	}

	state := &pickerState{
		stderr:   stderr,
		scanner:  scanner,
		items:    items,
		opts:     opts,
		pageSize: pageSize,
	}

	return state.loop()
}

// loop drives the interactive render, input, navigation, and selection cycle.
func (s *pickerState) loop() ([]PickerSelection, error) {
	for {
		visible := filterPickerItems(s.items, s.filter)
		totalPages := max(1, (len(visible)+s.pageSize-1)/s.pageSize)
		// Clamp page in case a newly applied filter shrank the result set.
		s.page = min(s.page, totalPages-1)

		s.renderPage(visible, totalPages)

		if !s.scanner.Scan() {
			// Distinguish I/O read failures from clean EOF (which aborts).
			if err := s.scanner.Err(); err != nil {
				return nil, &RuntimeError{Message: fmt.Sprintf("read picker input: %v", err), Err: err}
			}

			return abortPicker(s.stderr)
		}

		// Strip trailing CR so CRLF terminal or piped input parses cleanly.
		input := strings.TrimSpace(strings.TrimSuffix(s.scanner.Text(), "\r"))

		handled, aborted := s.handleNav(input, totalPages)
		if aborted {
			return abortPicker(s.stderr)
		}

		if handled {
			continue
		}

		chosen, err := parsePickerSelection(input, visible, s.opts.MultiSelect)
		if err != nil {
			_, _ = fmt.Fprintf(s.stderr, "%v\n", err)

			continue
		}

		return s.finalizeSelections(chosen)
	}
}

// filterPickerItems returns the subset of items matching filter (case-
// insensitive substring) while preserving each item's original 0-based index.
func filterPickerItems(items []PickerItem, filter string) []indexedItem {
	needle := strings.ToLower(filter)
	out := make([]indexedItem, 0, len(items))

	for i, item := range items {
		if needle != "" && !pickerItemMatches(item, needle) {
			continue
		}

		out = append(out, indexedItem{origIdx: i, item: item})
	}

	return out
}

// pickerItemMatches reports whether any display field of item contains needle
// (which must already be lowercased).
func pickerItemMatches(item PickerItem, needle string) bool {
	return strings.Contains(strings.ToLower(item.Name), needle) ||
		strings.Contains(strings.ToLower(item.Description), needle) ||
		strings.Contains(strings.ToLower(item.Badge), needle) ||
		strings.Contains(strings.ToLower(item.Meta), needle)
}

// renderPage writes the current page of visible items and the command prompt
// to stderr.
func (s *pickerState) renderPage(visible []indexedItem, totalPages int) {
	if s.opts.Title != "" {
		_, _ = fmt.Fprintf(s.stderr, "%s\n", s.opts.Title)
	}

	if s.filter != "" {
		_, _ = fmt.Fprintf(s.stderr, "Filter: %q (%d matching)\n", s.filter, len(visible))
	}

	if len(visible) == 0 {
		_, _ = fmt.Fprintln(s.stderr, "No matching items. Enter '/' to clear filter or 'q' to abort.")
		_, _ = fmt.Fprint(s.stderr, "> ")

		return
	}

	start := s.page * s.pageSize
	end := min(start+s.pageSize, len(visible))

	for i := start; i < end; i++ {
		renderPickerRow(s.stderr, i+1, visible[i].item)
	}

	s.renderPrompt(totalPages)
}

// renderPickerRow formats a single numbered row with optional badge,
// description, and metadata fields.
func renderPickerRow(stderr io.Writer, num int, item PickerItem) {
	var b strings.Builder
	fmt.Fprintf(&b, "  %2d) %s", num, item.Name)

	if item.Badge != "" {
		fmt.Fprintf(&b, " %s", item.Badge)
	}

	if item.Description != "" {
		fmt.Fprintf(&b, " — %s", item.Description)
	}

	if item.Meta != "" {
		fmt.Fprintf(&b, " (%s)", item.Meta)
	}

	_, _ = fmt.Fprintln(stderr, b.String())
}

// renderPrompt writes the context-sensitive prompt listing available controls.
func (s *pickerState) renderPrompt(totalPages int) {
	var controls []string
	if s.opts.MultiSelect {
		controls = append(controls, "number(s) e.g. 1,3-5", "a=all")
	} else {
		controls = append(controls, "number")
	}

	if totalPages > 1 {
		controls = append(controls, fmt.Sprintf("page %d/%d: n=next, p=prev", s.page+1, totalPages))
	}

	controls = append(controls, "/term=filter", "/=clear", "q=abort")
	_, _ = fmt.Fprintf(s.stderr, "Select [%s]: ", strings.Join(controls, ", "))
}

// handleNav processes quit ("q"), filter ("/term", "/"), and pagination ("n",
// "p") commands, returning (handled, aborted).
func (s *pickerState) handleNav(input string, totalPages int) (bool, bool) {
	if input == "q" || input == "Q" {
		return true, true
	}

	if input == "/" {
		s.filter = ""
		s.page = 0

		return true, false
	}

	if term, ok := strings.CutPrefix(input, "/"); ok {
		s.filter = strings.TrimSpace(term)
		s.page = 0

		return true, false
	}

	if totalPages > 1 && (input == "n" || input == "N") {
		s.page = min(s.page+1, totalPages-1)

		return true, false
	}

	if totalPages > 1 && (input == "p" || input == "P") {
		s.page = max(s.page-1, 0)

		return true, false
	}

	return false, false
}

// parsePickerSelection parses a 1-based user selection against visible items.
func parsePickerSelection(input string, visible []indexedItem, multiSelect bool) ([]indexedItem, error) {
	if input == "" || len(visible) == 0 {
		return nil, fmt.Errorf("invalid selection %q", input)
	}

	if multiSelect && (input == "a" || input == "A") {
		return slices.Clone(visible), nil
	}

	if !multiSelect {
		idx, err := parseOneIndex(input, len(visible))
		if err != nil {
			return nil, err
		}

		return []indexedItem{visible[idx-1]}, nil
	}

	return parseMultiSelection(input, visible)
}

// parseMultiSelection parses comma-separated 1-based indices and ranges (such
// as "1,3-5"), deduplicating repeated selections while preserving first-seen
// order.
func parseMultiSelection(input string, visible []indexedItem) ([]indexedItem, error) {
	seen := make(map[int]struct{})

	var out []indexedItem

	for part := range strings.SplitSeq(input, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, fmt.Errorf("invalid selection %q", input)
		}

		indices, err := parseIndexOrRange(part, len(visible))
		if err != nil {
			return nil, err
		}

		for _, idx := range indices {
			if _, dup := seen[idx]; dup {
				continue
			}

			seen[idx] = struct{}{}
			out = append(out, visible[idx-1])
		}
	}

	return out, nil
}

// parseIndexOrRange parses either a single 1-based index ("3") or an inclusive
// ascending range ("2-5") within [1, maxIdx].
func parseIndexOrRange(part string, maxIdx int) ([]int, error) {
	left, right, isRange := strings.Cut(part, "-")
	if !isRange {
		idx, err := parseOneIndex(part, maxIdx)
		if err != nil {
			return nil, err
		}

		return []int{idx}, nil
	}

	start, err := parseOneIndex(strings.TrimSpace(left), maxIdx)
	if err != nil {
		return nil, err
	}

	end, err := parseOneIndex(strings.TrimSpace(right), maxIdx)
	if err != nil {
		return nil, err
	}

	if start > end {
		return nil, fmt.Errorf("invalid range %q: start exceeds end", part)
	}

	indices := make([]int, 0, end-start+1)
	for i := start; i <= end; i++ {
		indices = append(indices, i)
	}

	return indices, nil
}

// parseOneIndex parses a 1-based integer within [1, maxIdx].
func parseOneIndex(raw string, maxIdx int) (int, error) {
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > maxIdx {
		return 0, fmt.Errorf("invalid selection %q (expected 1-%d)", raw, maxIdx)
	}

	return n, nil
}

// finalizeSelections converts chosen visible entries into PickerSelections,
// invoking OnConflictRename (sharing s.scanner so buffered input is preserved)
// for any conflicting item.
func (s *pickerState) finalizeSelections(chosen []indexedItem) ([]PickerSelection, error) {
	selections := make([]PickerSelection, 0, len(chosen))

	for _, entry := range chosen {
		chosenName := entry.item.Name
		if entry.item.Conflict && s.opts.OnConflictRename != nil {
			renamed, err := s.opts.OnConflictRename(entry.item, s.scanner, s.stderr)
			if err != nil {
				if _, isAbort := errors.AsType[*AbortError](err); isAbort {
					return abortPicker(s.stderr)
				}

				return nil, err
			}

			chosenName = renamed
		}

		selections = append(selections, PickerSelection{
			Index:      entry.origIdx,
			Item:       entry.item,
			ChosenName: chosenName,
		})
	}

	return selections, nil
}

// abortPicker writes the standard abort notice to stderr and returns
// *AbortError.
func abortPicker(stderr io.Writer) ([]PickerSelection, error) {
	_, _ = fmt.Fprintln(stderr, "Aborted.")

	return nil, &AbortError{}
}
