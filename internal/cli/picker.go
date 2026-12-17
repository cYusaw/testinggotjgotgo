package cli

import (
	"bufio"
	"cmp"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
)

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
type PickerSelection struct {
	Index      int
	Item       PickerItem
	ChosenName string
}

// ConflictRenameFunc prompts the user for an alternate store name when a
// conflicting candidate is selected. Returning AbortError aborts the picker.
type ConflictRenameFunc func(item PickerItem, scanner *bufio.Scanner, stderr io.Writer) (string, error)

// PickerOptions configures RunPicker.
type PickerOptions struct {
	Title            string
	MultiSelect      bool
	PageSize         int
	OnConflictRename ConflictRenameFunc
}

// RunPicker presents a zero-dependency line-oriented numbered menu on stderr
// and reads user commands from stdin. It supports 20-row pagination (n/p),
// single-select or multi-select (e.g. "2", "1,3-5", "a"), case-insensitive
// substring filtering ("/term", "/" to clear), clean abort ("q" or EOF ->
// "Aborted." on stderr and AbortError), and optional conflict rename prompts.
func RunPicker(
	stdin io.Reader,
	stderr io.Writer,
	items []PickerItem,
	opts PickerOptions,
) ([]PickerSelection, error) {
	if len(items) == 0 {
		return nil, nil
	}

	pageSize := cmp.Or(opts.PageSize, defaultPickerPageSize)
	scanner := bufio.NewScanner(stdin)
	filter := ""
	page := 0

	for {
		visible := filterPickerItems(items, filter)
		totalPages := max(1, (len(visible)+pageSize-1)/pageSize)
		page = min(page, totalPages-1)

		renderPickerPage(stderr, opts, visible, filter, page, pageSize, totalPages)

		if !scanner.Scan() {
			if err := scanner.Err(); err != nil {
				return nil, &RuntimeError{Message: fmt.Sprintf("read picker input: %v", err), Err: err}
			}

			return abortPicker(stderr)
		}

		input := strings.TrimSpace(strings.TrimSuffix(scanner.Text(), "\r"))

		if handled, nextFilter, nextPage, aborted := handlePickerNav(input, filter, page, totalPages); aborted {
			return abortPicker(stderr)
		} else if handled {
			filter = nextFilter
			page = nextPage

			continue
		}

		chosen, err := parsePickerSelection(input, visible, opts.MultiSelect)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "%v\n", err)

			continue
		}

		return finalizePickerSelections(chosen, opts.OnConflictRename, scanner, stderr)
	}
}

type indexedItem struct {
	origIdx int
	item    PickerItem
}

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

func pickerItemMatches(item PickerItem, needle string) bool {
	return strings.Contains(strings.ToLower(item.Name), needle) ||
		strings.Contains(strings.ToLower(item.Description), needle) ||
		strings.Contains(strings.ToLower(item.Badge), needle) ||
		strings.Contains(strings.ToLower(item.Meta), needle)
}

func renderPickerPage(
	stderr io.Writer,
	opts PickerOptions,
	visible []indexedItem,
	filter string,
	page, pageSize, totalPages int,
) {
	if opts.Title != "" {
		_, _ = fmt.Fprintf(stderr, "%s\n", opts.Title)
	}

	if filter != "" {
		_, _ = fmt.Fprintf(stderr, "Filter: %q (%d matching)\n", filter, len(visible))
	}

	if len(visible) == 0 {
		_, _ = fmt.Fprintln(stderr, "No matching items. Enter '/' to clear filter or 'q' to abort.")
		_, _ = fmt.Fprint(stderr, "> ")

		return
	}

	start := page * pageSize
	end := min(start+pageSize, len(visible))

	for i := start; i < end; i++ {
		renderPickerRow(stderr, i+1, visible[i].item)
	}

	renderPickerPrompt(stderr, opts.MultiSelect, page, totalPages)
}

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

func renderPickerPrompt(stderr io.Writer, multiSelect bool, page, totalPages int) {
	var controls []string
	if multiSelect {
		controls = append(controls, "number(s) e.g. 1,3-5", "a=all")
	} else {
		controls = append(controls, "number")
	}

	if totalPages > 1 {
		controls = append(controls, fmt.Sprintf("page %d/%d: n=next, p=prev", page+1, totalPages))
	}

	controls = append(controls, "/term=filter", "/=clear", "q=abort")
	_, _ = fmt.Fprintf(stderr, "Select [%s]: ", strings.Join(controls, ", "))
}

func handlePickerNav(input, filter string, page, totalPages int) (bool, string, int, bool) {
	if input == "q" || input == "Q" {
		return true, filter, page, true
	}

	if input == "/" {
		return true, "", 0, false
	}

	if term, ok := strings.CutPrefix(input, "/"); ok {
		return true, strings.TrimSpace(term), 0, false
	}

	if totalPages > 1 && (input == "n" || input == "N") {
		return true, filter, min(page+1, totalPages-1), false
	}

	if totalPages > 1 && (input == "p" || input == "P") {
		return true, filter, max(page-1, 0), false
	}

	return false, filter, page, false
}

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

func parseOneIndex(raw string, maxIdx int) (int, error) {
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > maxIdx {
		return 0, fmt.Errorf("invalid selection %q (expected 1-%d)", raw, maxIdx)
	}

	return n, nil
}

func finalizePickerSelections(
	chosen []indexedItem,
	onConflict ConflictRenameFunc,
	scanner *bufio.Scanner,
	stderr io.Writer,
) ([]PickerSelection, error) {
	selections := make([]PickerSelection, 0, len(chosen))

	for _, entry := range chosen {
		chosenName := entry.item.Name
		if entry.item.Conflict && onConflict != nil {
			renamed, err := onConflict(entry.item, scanner, stderr)
			if err != nil {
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

func abortPicker(stderr io.Writer) ([]PickerSelection, error) {
	_, _ = fmt.Fprintln(stderr, "Aborted.")

	return nil, &AbortError{}
}
