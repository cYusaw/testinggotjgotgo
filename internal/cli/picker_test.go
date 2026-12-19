// File picker_test.go tests interactive picker pagination, substring filtering,
// single/multi-select parsing, abort handling, and inline conflict renames.

package cli_test

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/not-lucky/ars/internal/cli"
)

func makePickerItems(n int) []cli.PickerItem {
	items := make([]cli.PickerItem, n)
	for i := range n {
		items[i] = cli.PickerItem{
			Name:        fmt.Sprintf("skill-%02d", i+1),
			Description: fmt.Sprintf("Description for skill %02d", i+1),
		}
	}

	return items
}

func TestRunPicker_Selection(t *testing.T) {
	t.Parallel()

	t.Run("single select", func(t *testing.T) {
		t.Parallel()

		var stderr bytes.Buffer

		got, err := cli.RunPicker(
			strings.NewReader("2\n"),
			&stderr,
			makePickerItems(3),
			cli.PickerOptions{Title: "Pick one:"},
		)
		if err != nil {
			t.Fatalf("RunPicker error: %v", err)
		}

		if len(got) != 1 || got[0].Item.Name != "skill-02" {
			t.Fatalf("got %+v, want skill-02", got)
		}
	})

	t.Run("multi select with ranges and dedup", func(t *testing.T) {
		t.Parallel()

		var stderr bytes.Buffer

		got, err := cli.RunPicker(
			strings.NewReader("1,3-5,4\n"),
			&stderr,
			makePickerItems(6),
			cli.PickerOptions{MultiSelect: true},
		)
		if err != nil {
			t.Fatalf("RunPicker error: %v", err)
		}

		names := make([]string, len(got))
		for i, sel := range got {
			names[i] = sel.Item.Name
		}

		want := []string{"skill-01", "skill-03", "skill-04", "skill-05"}
		if !slices.Equal(names, want) {
			t.Errorf("names = %v, want %v", names, want)
		}
	})

	t.Run("multi select all", func(t *testing.T) {
		t.Parallel()

		var stderr bytes.Buffer

		got, err := cli.RunPicker(
			strings.NewReader("a\n"),
			&stderr,
			makePickerItems(3),
			cli.PickerOptions{MultiSelect: true},
		)
		if err != nil {
			t.Fatalf("RunPicker error: %v", err)
		}

		if len(got) != 3 {
			t.Fatalf("len(got) = %d, want 3", len(got))
		}
	})
}

func TestRunPicker_PaginationAndFilter(t *testing.T) {
	t.Parallel()

	t.Run("pagination n and p with 25 items", func(t *testing.T) {
		t.Parallel()

		var stderr bytes.Buffer

		got, err := cli.RunPicker(
			strings.NewReader("n\np\n22\n"),
			&stderr,
			makePickerItems(25),
			cli.PickerOptions{},
		)
		if err != nil {
			t.Fatalf("RunPicker error: %v", err)
		}

		if len(got) != 1 || got[0].Item.Name != "skill-22" {
			t.Fatalf("got %+v, want skill-22", got)
		}

		if !strings.Contains(stderr.String(), "page 2/2") {
			t.Errorf("expected page 2/2 prompt in stderr: %q", stderr.String())
		}
	})

	t.Run("negative PageSize falls back to default", func(t *testing.T) {
		t.Parallel()

		var stderr bytes.Buffer

		got, err := cli.RunPicker(
			strings.NewReader("1\n"),
			&stderr,
			makePickerItems(3),
			cli.PickerOptions{PageSize: -5},
		)
		if err != nil {
			t.Fatalf("RunPicker error: %v", err)
		}

		if len(got) != 1 || got[0].Item.Name != "skill-01" {
			t.Fatalf("got %+v, want skill-01", got)
		}

		if !strings.Contains(stderr.String(), "skill-01") {
			t.Errorf("expected rendered rows on stderr, got %q", stderr.String())
		}
	})

	t.Run("filter term and clear filter", func(t *testing.T) {
		t.Parallel()

		var stderr bytes.Buffer

		got, err := cli.RunPicker(
			strings.NewReader("/05\n/\n1\n"),
			&stderr,
			makePickerItems(6),
			cli.PickerOptions{},
		)
		if err != nil {
			t.Fatalf("RunPicker error: %v", err)
		}

		if len(got) != 1 || got[0].Item.Name != "skill-01" {
			t.Fatalf("got %+v, want skill-01 after clearing filter", got)
		}
	})
}

func TestRunPicker_AbortAndConflictRename(t *testing.T) {
	t.Parallel()

	t.Run("abort on q prints Aborted", func(t *testing.T) {
		t.Parallel()

		var stderr bytes.Buffer

		_, err := cli.RunPicker(
			strings.NewReader("q\n"),
			&stderr,
			makePickerItems(3),
			cli.PickerOptions{},
		)
		if _, ok := errors.AsType[*cli.AbortError](err); !ok {
			t.Fatalf("err = %v, want *AbortError", err)
		}

		if !strings.Contains(stderr.String(), "Aborted.") {
			t.Errorf("stderr = %q, want Aborted.", stderr.String())
		}
	})

	t.Run("abort on EOF prints Aborted", func(t *testing.T) {
		t.Parallel()

		var stderr bytes.Buffer

		_, err := cli.RunPicker(
			strings.NewReader(""),
			&stderr,
			makePickerItems(3),
			cli.PickerOptions{},
		)
		if _, ok := errors.AsType[*cli.AbortError](err); !ok {
			t.Fatalf("err = %v, want *AbortError", err)
		}

		if !strings.Contains(stderr.String(), "Aborted.") {
			t.Errorf("stderr = %q, want Aborted.", stderr.String())
		}
	})

	t.Run("conflict rename callback", func(t *testing.T) {
		t.Parallel()

		items := []cli.PickerItem{
			{Name: "review", Badge: "[conflict: different source]", Conflict: true},
		}

		var stderr bytes.Buffer

		got, err := cli.RunPicker(
			strings.NewReader("1\nreview-alt\n"),
			&stderr,
			items,
			cli.PickerOptions{
				OnConflictRename: func(_ cli.PickerItem, scanner *bufio.Scanner, _ io.Writer) (string, error) {
					if !scanner.Scan() {
						return "", &cli.AbortError{}
					}

					return strings.TrimSpace(scanner.Text()), nil
				},
			},
		)
		if err != nil {
			t.Fatalf("RunPicker error: %v", err)
		}

		if len(got) != 1 || got[0].ChosenName != "review-alt" {
			t.Fatalf("got %+v, want ChosenName=review-alt", got)
		}
	})

	t.Run("conflict rename abort prints Aborted", func(t *testing.T) {
		t.Parallel()

		items := []cli.PickerItem{
			{Name: "review", Badge: "[conflict: different source]", Conflict: true},
		}

		var stderr bytes.Buffer

		_, err := cli.RunPicker(
			strings.NewReader("1\n"),
			&stderr,
			items,
			cli.PickerOptions{
				OnConflictRename: func(_ cli.PickerItem, _ *bufio.Scanner, _ io.Writer) (string, error) {
					return "", &cli.AbortError{}
				},
			},
		)
		if _, ok := errors.AsType[*cli.AbortError](err); !ok {
			t.Fatalf("err = %v, want *AbortError", err)
		}

		if !strings.Contains(stderr.String(), "Aborted.") {
			t.Errorf("stderr = %q, want Aborted.", stderr.String())
		}
	})
}
