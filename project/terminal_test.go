package project

import (
	"bufio"
	"io"
	"os"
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

func TestParseSelectorChoiceLimitsInputToFiveDigits(t *testing.T) {
	if got, valid := parseSelectorChoice([]byte("12345"), 99999); !valid || got != 12345 {
		t.Fatalf("parseSelectorChoice() = (%d, %t), want (12345, true)", got, valid)
	}
	if _, valid := parseSelectorChoice([]byte("123456"), 999999); valid {
		t.Fatal("parseSelectorChoice() accepted more than five digits")
	}
}

func TestTerminalUISelectDiscardsOversizedInputWithoutLeakingIt(t *testing.T) {
	const pasted = "ghp_example_private_token_that_must_not_appear"
	for _, test := range []struct {
		name       string
		pasted     string
		afterPaste string
		wantEOF    bool
	}{
		{name: "continues after oversized numeric choice", pasted: "123456", afterPaste: "0\n"},
		{name: "EOF after pasted token", pasted: pasted, wantEOF: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			output, err := os.CreateTemp(t.TempDir(), "selector-output-")
			if err != nil {
				t.Fatal(err)
			}
			defer output.Close()

			input := test.pasted + "\n"
			ui := &TerminalUI{
				output:      output,
				reader:      bufio.NewReader(strings.NewReader(input + test.afterPaste)),
				interactive: true,
			}
			_, selectErr := ui.Select("Settings", []string{"First choice"})
			if test.wantEOF && selectErr != io.EOF {
				t.Fatalf("Select() error = %v, want EOF", selectErr)
			}
			if !test.wantEOF && selectErr != nil {
				t.Fatalf("Select() error = %v, want nil", selectErr)
			}
			if selectErr != nil && strings.Contains(selectErr.Error(), test.pasted) {
				t.Fatal("selector error leaked the pasted input")
			}
			if _, err := output.Seek(0, io.SeekStart); err != nil {
				t.Fatal(err)
			}
			contents, err := io.ReadAll(output)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(contents), test.pasted) {
				t.Fatal("selector output leaked the pasted input")
			}
			if !strings.Contains(string(contents), "Choice (input hidden): ") {
				t.Fatal("selector prompt did not state that choice input is hidden")
			}
			if !strings.Contains(string(contents), "Enter one of the listed numbers") {
				t.Fatal("oversized input was not rejected with the generic selector message")
			}
		})
	}
}
