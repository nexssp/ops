package project

import (
	"bufio"
	"errors"
	"io"
	"os"
	"runtime"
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

func TestReadVisibleChoiceInputEchoesAtMostFiveCharacters(t *testing.T) {
	for _, test := range []struct {
		name         string
		input        string
		wantLine     string
		wantEcho     string
		wantOverflow bool
	}{
		{name: "short choice", input: "2\r", wantLine: "2", wantEcho: "2"},
		{name: "oversized pasted value", input: "ghp_example_private_token\r", wantLine: "ghp_e", wantEcho: "ghp_e", wantOverflow: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output strings.Builder
			line, overflow, err := readVisibleChoiceInput(strings.NewReader(test.input), &output)
			if err != nil {
				t.Fatalf("readVisibleChoiceInput() error = %v", err)
			}
			if string(line) != test.wantLine || overflow != test.wantOverflow {
				t.Fatalf("readVisibleChoiceInput() = (%q, %t), want (%q, %t)", line, overflow, test.wantLine, test.wantOverflow)
			}
			if got := output.String(); got != test.wantEcho {
				t.Fatalf("visible echo = %q, want %q", got, test.wantEcho)
			}
		})
	}
}

func TestReadVisibleChoiceInputTreatsCtrlCAsInterrupt(t *testing.T) {
	var output strings.Builder
	_, _, err := readVisibleChoiceInput(strings.NewReader("\x03"), &output)
	if !errors.Is(err, errTerminalInputInterrupted) {
		t.Fatalf("readVisibleChoiceInput() error = %v, want terminal interrupt", err)
	}
	if output.Len() != 0 {
		t.Fatalf("Ctrl+C produced visible input %q", output.String())
	}
}

func TestReadVisibleChoiceInputWindowsLineEnding(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows console input behavior")
	}
	var output strings.Builder
	line, overflow, err := readVisibleChoiceInput(strings.NewReader("\n2\r"), &output)
	if err != nil || string(line) != "2" || overflow {
		t.Fatalf("readVisibleChoiceInput() = (%q, %t, %v), want (%q, false, nil)", line, overflow, err, "2")
	}
	if got := output.String(); got != "2" {
		t.Fatalf("visible echo = %q, want %q", got, "2")
	}
}

func TestReadVisiblePromptInputEchoesTypedValueAndBackspace(t *testing.T) {
	var output strings.Builder
	value, err := readVisiblePromptInput(strings.NewReader("abc\x7fD\r"), &output)
	if err != nil {
		t.Fatalf("readVisiblePromptInput() error = %v", err)
	}
	if got, want := string(value), "abD"; got != want {
		t.Fatalf("readVisiblePromptInput() = %q, want %q", got, want)
	}
	if got, want := output.String(), "abc\b \bD"; got != want {
		t.Fatalf("visible prompt echo = %q, want %q", got, want)
	}
}

func TestReadVisiblePromptInputTreatsCtrlCAsInterrupt(t *testing.T) {
	var output strings.Builder
	_, err := readVisiblePromptInput(strings.NewReader("\x03"), &output)
	if !errors.Is(err, errTerminalInputInterrupted) {
		t.Fatalf("readVisiblePromptInput() error = %v, want terminal interrupt", err)
	}
	if output.Len() != 0 {
		t.Fatalf("Ctrl+C produced visible input %q", output.String())
	}
}

func TestTerminalUISelectEchoesShortChoice(t *testing.T) {
	output, err := os.CreateTemp(t.TempDir(), "selector-output-")
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()

	ui := &TerminalUI{
		output:      output,
		reader:      bufio.NewReader(strings.NewReader("2\n")),
		interactive: true,
	}
	choice, err := ui.Select("Settings", []string{"First choice", "Second choice"})
	if err != nil || choice != 2 {
		t.Fatalf("Select() = (%d, %v), want (2, nil)", choice, err)
	}
	if _, err := output.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	contents, err := io.ReadAll(output)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(contents), "Choice: 2\n") {
		t.Fatalf("selector did not visibly echo the short choice: %q", contents)
	}
}

func TestTerminalUIConfirmUsesYesNoPromptWithoutSetupChoices(t *testing.T) {
	for _, test := range []struct {
		name      string
		input     string
		confirmed bool
	}{
		{name: "yes", input: "Yes\n", confirmed: true},
		{name: "no", input: "n\n", confirmed: false},
		{name: "default no", input: "\n", confirmed: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			output, err := os.CreateTemp(t.TempDir(), "confirm-output-")
			if err != nil {
				t.Fatal(err)
			}
			defer output.Close()
			ui := &TerminalUI{
				output:      output,
				reader:      bufio.NewReader(strings.NewReader(test.input)),
				interactive: true,
			}
			confirmed, err := ui.Confirm("Proceed with this operation?")
			if err != nil || confirmed != test.confirmed {
				t.Fatalf("Confirm() = (%t, %v), want (%t, nil)", confirmed, err, test.confirmed)
			}
			if _, err := output.Seek(0, io.SeekStart); err != nil {
				t.Fatal(err)
			}
			contents, err := io.ReadAll(output)
			if err != nil {
				t.Fatal(err)
			}
			text := string(contents)
			if !strings.Contains(text, "Confirm [y/N]:") {
				t.Fatalf("confirmation did not show a Yes/No prompt: %q", text)
			}
			for _, unrelated := range []string{"Apply changes", "Return to editing", "Back/exit"} {
				if strings.Contains(text, unrelated) {
					t.Fatalf("confirmation displayed unrelated setup choice %q: %q", unrelated, text)
				}
			}
		})
	}
}

func TestTerminalUIReadsConsecutivePromptChoicePromptLines(t *testing.T) {
	input, err := os.CreateTemp(t.TempDir(), "terminal-input-")
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	if _, err := input.WriteString("first value\n2\nlast value\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}

	output, err := os.CreateTemp(t.TempDir(), "terminal-output-")
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()

	ui := &TerminalUI{input: input, output: output, interactive: true}
	first, err := ui.Prompt(Setting{Label: "First value"})
	if err != nil || first != "first value" {
		t.Fatalf("first Prompt() = (%q, %v), want (%q, nil)", first, err, "first value")
	}
	choice, err := ui.Select("Next", []string{"First choice", "Second choice"})
	if err != nil || choice != 2 {
		t.Fatalf("Select() = (%d, %v), want (2, nil)", choice, err)
	}
	last, err := ui.Prompt(Setting{Label: "Last value"})
	if err != nil || last != "last value" {
		t.Fatalf("last Prompt() = (%q, %v), want (%q, nil)", last, err, "last value")
	}
}

func TestTerminalUIPromptShowsRequiredFormatGuidance(t *testing.T) {
	input, err := os.CreateTemp(t.TempDir(), "format-prompt-input-")
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	if _, err := input.WriteString("abcd\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	output, err := os.CreateTemp(t.TempDir(), "format-prompt-output-")
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()

	ui := &TerminalUI{input: input, output: output, interactive: true}
	value, err := ui.Prompt(Setting{
		Label: "Backup key", Type: SettingString, Required: true,
		Description: "Used for encrypted snapshots", Format: "64 hexadecimal characters (32 bytes)",
	})
	if err != nil || value != "abcd" {
		t.Fatalf("Prompt() = (%q, %v), want the supplied value", value, err)
	}
	if _, err := output.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	contents, err := io.ReadAll(output)
	if err != nil {
		t.Fatal(err)
	}
	text := string(contents)
	for _, want := range []string{"Used for encrypted snapshots", "Required format: 64 hexadecimal characters (32 bytes)", "Value:"} {
		if !strings.Contains(text, want) {
			t.Errorf("prompt = %q, want it to include %q", text, want)
		}
	}
}

func TestTerminalUISelectDiscardsOversizedInputWithoutLeakingIt(t *testing.T) {
	const pasted = "ghp_example_private_token_that_must_not_appear"
	for _, test := range []struct {
		name       string
		pasted     string
		afterPaste string
		wantEcho   string
		wantEOF    bool
	}{
		{name: "continues after oversized numeric choice", pasted: "123456", afterPaste: "0\n", wantEcho: "12345"},
		{name: "EOF after pasted token", pasted: pasted, wantEcho: "ghp_e", wantEOF: true},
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
			if !strings.Contains(string(contents), "Choice: "+test.wantEcho+"\n") {
				t.Fatalf("selector did not echo only the allowed characters: %q", contents)
			}
			if !strings.Contains(string(contents), "Enter one of the listed numbers") {
				t.Fatal("oversized input was not rejected with the generic selector message")
			}
		})
	}
}
