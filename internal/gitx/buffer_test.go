package gitx

import "testing"

func TestLimitedBufferTruncation(t *testing.T) {
	t.Parallel()

	buf := newLimitedBuffer(5)

	n, err := buf.Write([]byte("abc"))
	if err != nil || n != 3 || buf.truncated {
		t.Fatalf("first write = (%d, %v, truncated=%v), want (3, nil, false)", n, err, buf.truncated)
	}

	n, err = buf.Write([]byte("defgh"))
	if err != nil || n != 5 || !buf.truncated {
		t.Fatalf("second write = (%d, %v, truncated=%v), want (5, nil, true)", n, err, buf.truncated)
	}

	if got := buf.String(); got != "abcde" {
		t.Fatalf("buf.String() = %q, want %q", got, "abcde")
	}
}
