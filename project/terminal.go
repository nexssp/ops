package project

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/term"
)

type TerminalUI struct {
	input       *os.File
	output      *os.File
	reader      *bufio.Reader
	interactive bool
	color       bool
}

const (
	setupStatusRequired     = "REQUIRED"
	setupStatusSet          = "SET"
	setupStatusPending      = "PENDING"
	setupStatusAttention    = "NEEDS ATTENTION"
	setupStatusOptional     = "OPTIONAL"
	maxSelectorChoiceLength = 5
)

// NewTerminalUI creates the standard terminal UI. Color is enabled only when
// both streams are terminals and NO_COLOR is not set.
func NewTerminalUI(input, output *os.File) *TerminalUI {
	interactive := input != nil && output != nil && term.IsTerminal(int(input.Fd())) && term.IsTerminal(int(output.Fd()))
	_, noColor := os.LookupEnv("NO_COLOR")
	color := interactive && !noColor && os.Getenv("TERM") != "dumb"
	var reader *bufio.Reader
	if input != nil {
		reader = bufio.NewReaderSize(input, 1)
	}
	return &TerminalUI{input: input, output: output, reader: reader, interactive: interactive, color: color}
}

func (ui *TerminalUI) Interactive() bool { return ui.interactive }

func (ui *TerminalUI) Info(message string) {
	ui.printStyled("", message)
}

func (ui *TerminalUI) Success(message string) {
	ui.printStyled("32", message)
}

func (ui *TerminalUI) Warn(message string) {
	ui.printStyled("33", message)
}

func (ui *TerminalUI) Error(message string) {
	ui.printStyled("31", message)
}

func (ui *TerminalUI) fieldStatus(status, label string) {
	code, _ := setupStatusColor(status)
	ui.printStyled(code, fmt.Sprintf("[%s] %s", status, label))
}

func setupStatusColor(status string) (string, bool) {
	switch status {
	case setupStatusRequired, "REQUIRED MISSING":
		return "91", true
	case setupStatusSet:
		return "32", true
	case setupStatusPending:
		return "36", true
	case setupStatusAttention, "DEFAULT":
		return "33", true
	case setupStatusOptional:
		return "", true
	default:
		return "", false
	}
}

func setupOptionStatus(option string) (string, bool) {
	if !strings.HasPrefix(option, "[") {
		return "", false
	}
	status, _, found := strings.Cut(option[1:], "]")
	if !found {
		return "", false
	}
	_, known := setupStatusColor(status)
	return status, known
}

func (ui *TerminalUI) printStyled(code, message string) {
	if ui.output == nil {
		return
	}
	message = safeTerminalText(message)
	if ui.color && code != "" {
		_, _ = fmt.Fprintf(ui.output, "\x1b[%sm%s\x1b[0m\n", code, message)
		return
	}
	_, _ = fmt.Fprintln(ui.output, message)
}

// Select displays numbered choices. It returns 0 for back/exit and 1..N for
// the listed options.
func (ui *TerminalUI) Select(title string, options []string) (int, error) {
	if !ui.interactive || ui.reader == nil || ui.output == nil {
		return 0, fmt.Errorf("interactive terminal input is unavailable")
	}
	for {
		_, _ = fmt.Fprintln(ui.output, safeTerminalText(title))
		for index, option := range options {
			line := fmt.Sprintf("  %d) %s", index+1, option)
			code := ""
			if status, ok := setupOptionStatus(option); ok {
				code, _ = setupStatusColor(status)
			}
			ui.printStyled(code, line)
		}
		_, _ = fmt.Fprintln(ui.output, "  0) Back/exit")
		_, _ = fmt.Fprint(ui.output, "Choice (input hidden): ")
		line, err := ui.readChoiceLine()
		_, _ = fmt.Fprintln(ui.output)
		if err != nil {
			clear(line)
			return 0, err
		}
		choice, valid := parseSelectorChoice(line, len(options))
		clear(line)
		if !valid {
			ui.Error("Enter one of the listed numbers, or 0 to go back/exit.")
			continue
		}
		return choice, nil
	}
}

func (ui *TerminalUI) readChoiceLine() ([]byte, error) {
	if ui.input != nil && term.IsTerminal(int(ui.input.Fd())) {
		return term.ReadPassword(int(ui.input.Fd()))
	}
	line, err := ui.readLine()
	if err != nil {
		return nil, err
	}
	return []byte(line), nil
}

func parseSelectorChoice(line []byte, optionCount int) (int, bool) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || len(line) > maxSelectorChoiceLength {
		return 0, false
	}
	for _, digit := range line {
		if digit < '0' || digit > '9' {
			return 0, false
		}
	}
	choice, err := strconv.Atoi(string(line))
	if err != nil || choice < 0 || choice > optionCount {
		return 0, false
	}
	return choice, true
}

func (ui *TerminalUI) Prompt(setting Setting) (string, error) {
	if !ui.interactive || ui.input == nil || ui.output == nil {
		return "", fmt.Errorf("interactive terminal input is unavailable")
	}
	label := safeTerminalText(setting.Label)
	if setting.Required {
		label += " (required)"
	} else {
		label += " (optional)"
	}
	if setting.Description != "" {
		label += " — " + safeTerminalText(setting.Description)
	}
	if setting.Secret {
		_, _ = fmt.Fprintf(ui.output, "%s\nValue (input hidden): ", label)
		value, err := term.ReadPassword(int(ui.input.Fd()))
		_, _ = fmt.Fprintln(ui.output)
		if err != nil {
			clear(value)
			return "", err
		}
		result := string(value)
		clear(value)
		return result, nil
	}
	_, _ = fmt.Fprintf(ui.output, "%s\nValue: ", label)
	return ui.readLine()
}

func (ui *TerminalUI) Confirm(message string) (bool, error) {
	choice, err := ui.Select(message, []string{"Apply changes", "Return to editing"})
	if err != nil {
		return false, err
	}
	return choice == 1, nil
}

func (ui *TerminalUI) readLine() (string, error) {
	line, err := ui.reader.ReadString('\n')
	if err != nil && !(err == io.EOF && len(line) != 0) {
		return "", err
	}
	line = strings.TrimSuffix(line, "\n")
	line = strings.TrimSuffix(line, "\r")
	return line, nil
}

func safeTerminalText(value string) string {
	return strings.Map(func(char rune) rune {
		if unicode.IsControl(char) {
			return ' '
		}
		return char
	}, value)
}
