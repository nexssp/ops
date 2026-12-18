package project

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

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
	setupStatusReady        = "READY"
	setupStatusSet          = "SET"
	setupStatusNotApplied   = "SET-NOT-APPLIED"
	setupStatusAttention    = "NEEDS ATTENTION"
	setupStatusInvalid      = "INVALID"
	setupStatusOptional     = "OPTIONAL"
	maxSelectorChoiceLength = 5
)

var errTerminalInputInterrupted = errors.New("terminal input interrupted")

// NewTerminalUI creates the standard terminal UI. Color is enabled only when
// both streams are terminals and NO_COLOR is not set.
func NewTerminalUI(input, output *os.File) *TerminalUI {
	interactive := input != nil && output != nil && term.IsTerminal(int(input.Fd())) && term.IsTerminal(int(output.Fd()))
	_, noColor := os.LookupEnv("NO_COLOR")
	color := interactive && !noColor && os.Getenv("TERM") != "dumb"
	var reader *bufio.Reader
	if input != nil && !interactive {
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
	case setupStatusReady, setupStatusSet:
		return "32", true
	case setupStatusInvalid:
		return "91", true
	case setupStatusNotApplied:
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
	if !ui.interactive || (ui.input == nil && ui.reader == nil) || ui.output == nil {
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
		_, _ = fmt.Fprint(ui.output, "Choice: ")
		line, overflow, err := ui.readChoiceLine()
		_, _ = fmt.Fprintln(ui.output)
		if err != nil {
			clear(line)
			return 0, err
		}
		choice, valid := 0, false
		if !overflow {
			choice, valid = parseSelectorChoice(line, len(options))
		}
		clear(line)
		if !valid {
			ui.Error("Enter one of the listed numbers, or 0 to go back/exit.")
			continue
		}
		return choice, nil
	}
}

func (ui *TerminalUI) readChoiceLine() ([]byte, bool, error) {
	if ui.input != nil && term.IsTerminal(int(ui.input.Fd())) {
		// Raw mode disables terminal echo and signal processing so the selector can bound echo.
		state, err := term.MakeRaw(int(ui.input.Fd()))
		if err != nil {
			return nil, false, err
		}
		line, overflow, readErr := readVisibleChoiceInput(ui.input, ui.output)
		if restoreErr := term.Restore(int(ui.input.Fd()), state); restoreErr != nil {
			return nil, false, fmt.Errorf("restore terminal input mode: %w", restoreErr)
		}
		return line, overflow, readErr
	}
	line, err := ui.readLine()
	if err != nil {
		return nil, false, err
	}
	input := []byte(line)
	if bytes.IndexByte(input, '\x03') >= 0 {
		return nil, false, errTerminalInputInterrupted
	}
	overflow := len(input) > maxSelectorChoiceLength
	if overflow {
		input = input[:maxSelectorChoiceLength]
	}
	if err := echoChoiceInput(input, ui.output); err != nil {
		return nil, false, err
	}
	return input, overflow, nil
}

func readVisibleChoiceInput(input io.Reader, output io.Writer) ([]byte, bool, error) {
	line := make([]byte, 0, maxSelectorChoiceLength)
	overflow := false
	var next [1]byte
	for {
		_, err := io.ReadFull(input, next[:])
		if err != nil {
			if err == io.EOF && (len(line) > 0 || overflow) {
				return line, overflow, nil
			}
			return nil, false, err
		}
		switch next[0] {
		case '\r':
			return line, overflow, nil
		case '\n':
			if runtime.GOOS != "windows" {
				return line, overflow, nil
			}
			// Windows console input can send LF before CR; wait for CR like ReadPassword does.
		case '\x03':
			return nil, false, errTerminalInputInterrupted
		case '\b', '\x7f':
			if !overflow && len(line) > 0 {
				line = line[:len(line)-1]
				if _, err := io.WriteString(output, "\b \b"); err != nil {
					return nil, false, err
				}
			}
		default:
			if next[0] < ' ' || next[0] > '~' {
				overflow = true
				continue
			}
			if len(line) == maxSelectorChoiceLength {
				overflow = true
				continue
			}
			line = append(line, next[0])
			if err := echoChoiceInput(line[len(line)-1:], output); err != nil {
				return nil, false, err
			}
		}
	}
}

func echoChoiceInput(input []byte, output io.Writer) error {
	for _, char := range input {
		if char < ' ' || char > '~' {
			continue
		}
		if _, err := output.Write([]byte{char}); err != nil {
			return err
		}
	}
	return nil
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
	if setting.Format != "" {
		label += " — Required format: " + safeTerminalText(setting.Format)
	}
	if setting.Secret {
		promptLabel := "Value (input hidden)"
		if setting.Generate != nil {
			promptLabel += "; type :generate to create one"
		}
		_, _ = fmt.Fprintf(ui.output, "%s\n%s: ", label, promptLabel)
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
	return ui.readPromptLine()
}

func (ui *TerminalUI) readPromptLine() (string, error) {
	if ui.input == nil || !term.IsTerminal(int(ui.input.Fd())) {
		return ui.readLine()
	}
	state, err := term.MakeRaw(int(ui.input.Fd()))
	if err != nil {
		return "", err
	}
	value, readErr := readVisiblePromptInput(ui.input, ui.output)
	if restoreErr := term.Restore(int(ui.input.Fd()), state); restoreErr != nil {
		clear(value)
		return "", fmt.Errorf("restore terminal input mode: %w", restoreErr)
	}
	_, _ = fmt.Fprintln(ui.output)
	if readErr != nil {
		clear(value)
		return "", readErr
	}
	result := string(value)
	clear(value)
	return result, nil
}

func readVisiblePromptInput(input io.Reader, output io.Writer) ([]byte, error) {
	line := make([]byte, 0, 128)
	var next [1]byte
	escapeState := 0
	for {
		_, err := io.ReadFull(input, next[:])
		if err != nil {
			if err == io.EOF && len(line) > 0 {
				return line, nil
			}
			return nil, err
		}
		char := next[0]
		if escapeState != 0 {
			if escapeState == 1 {
				if char == '[' || char == 'O' {
					escapeState = 2
				} else {
					escapeState = 0
				}
			} else if char >= 0x40 && char <= 0x7e {
				escapeState = 0
			}
			continue
		}
		switch char {
		case '\r':
			return line, nil
		case '\n':
			if runtime.GOOS != "windows" {
				return line, nil
			}
		case '\x03':
			return nil, errTerminalInputInterrupted
		case '\x1b':
			escapeState = 1
		case '\b', '\x7f':
			if len(line) > 0 {
				_, size := utf8.DecodeLastRune(line)
				if size == 0 {
					size = 1
				}
				line = line[:len(line)-size]
				if _, err := io.WriteString(output, "\b \b"); err != nil {
					return nil, err
				}
			}
		default:
			if char < ' ' {
				continue
			}
			line = append(line, char)
			if _, err := output.Write(next[:]); err != nil {
				return nil, err
			}
		}
	}
}

func (ui *TerminalUI) Confirm(message string) (bool, error) {
	if !ui.interactive || (ui.input == nil && ui.reader == nil) || ui.output == nil {
		return false, fmt.Errorf("interactive terminal input is unavailable")
	}
	for {
		_, _ = fmt.Fprintln(ui.output, safeTerminalText(message))
		_, _ = fmt.Fprint(ui.output, "Confirm [y/N]: ")
		line, overflow, err := ui.readChoiceLine()
		_, _ = fmt.Fprintln(ui.output)
		if err != nil {
			clear(line)
			return false, err
		}
		choice := strings.ToLower(strings.TrimSpace(string(line)))
		clear(line)
		if !overflow {
			switch choice {
			case "", "n", "no":
				return false, nil
			case "y", "yes":
				return true, nil
			}
		}
		ui.Error("Enter y/yes or n/no.")
	}
}

func (ui *TerminalUI) readLine() (string, error) {
	if ui.reader == nil {
		if ui.input == nil {
			return "", fmt.Errorf("terminal input is unavailable")
		}
		var line strings.Builder
		var next [1]byte
		for {
			_, err := io.ReadFull(ui.input, next[:])
			if err != nil {
				if err == io.EOF && line.Len() > 0 {
					break
				}
				return "", err
			}
			if next[0] == '\n' {
				break
			}
			line.WriteByte(next[0])
		}
		return strings.TrimSuffix(line.String(), "\r"), nil
	}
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
