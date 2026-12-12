package project

import (
	"strings"
	"testing"
)

func TestSafeTerminalTextRemovesControlCharacters(t *testing.T) {
	got := safeTerminalText("provider\x1b[31m\nmessage\r\t")
	if strings.ContainsAny(got, "\x1b\n\r\t") {
		t.Fatalf("terminal text retained control characters: %q", got)
	}
	if strings.Contains(got, "[31m") == false {
		t.Fatalf("sanitizer removed visible text unexpectedly: %q", got)
	}
}
