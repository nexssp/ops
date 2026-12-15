package project

import (
	"bytes"
	"testing"
)

func TestSSHDiagnosticBufferIsBoundedAndTracksTruncation(t *testing.T) {
	buffer := sshDiagnosticBuffer{limit: 8}
	input := []byte("0123456789abcdef")
	written, err := buffer.Write(input)
	if err != nil {
		t.Fatalf("Write() error = %v, want nil", err)
	}
	if written != len(input) {
		t.Fatalf("Write() = %d, want %d", written, len(input))
	}
	if len(buffer.data) != buffer.limit {
		t.Fatalf("captured %d bytes, want bounded limit %d", len(buffer.data), buffer.limit)
	}
	if !bytes.Equal(buffer.data, input[:buffer.limit]) {
		t.Fatalf("captured bytes = %q, want first %q", buffer.data, input[:buffer.limit])
	}
	if !buffer.truncated {
		t.Fatal("truncated = false, want true after bytes exceeded the limit")
	}

	exact := sshDiagnosticBuffer{limit: len(input)}
	if _, err := exact.Write(input); err != nil {
		t.Fatalf("Write() at exact limit error = %v, want nil", err)
	}
	if exact.truncated {
		t.Fatal("truncated = true, want false when input exactly matches the limit")
	}
}
