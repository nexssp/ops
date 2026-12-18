package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/nexssp/ops/project"
)

func handleOperationLog(args []string) error {
	for _, argument := range args {
		if argument == "--help" || argument == "-h" {
			fmt.Print("Usage: nexssops log [list|latest|show <log-id>|<log-id>]\n")
			fmt.Println("List recent failed command logs, show the latest log, or inspect one by ID.")
			return nil
		}
	}

	store, err := project.NewDefaultOperationLogStore()
	if err != nil {
		return fmt.Errorf("resolve local diagnostic log storage: %w", err)
	}
	if len(args) == 0 {
		return listOperationLogs(store)
	}

	switch strings.ToLower(args[0]) {
	case "list":
		if len(args) != 1 {
			return fmt.Errorf("usage: nexssops log list")
		}
		return listOperationLogs(store)
	case "latest":
		if len(args) != 1 {
			return fmt.Errorf("usage: nexssops log latest")
		}
		entry, err := store.Latest()
		if err != nil {
			return err
		}
		printOperationLog(entry)
		return nil
	case "show":
		if len(args) != 2 {
			return fmt.Errorf("usage: nexssops log show <log-id>")
		}
		return showOperationLog(store, args[1])
	default:
		if len(args) != 1 {
			return fmt.Errorf("usage: nexssops log [list|latest|show <log-id>|<log-id>]")
		}
		return showOperationLog(store, args[0])
	}
}

func listOperationLogs(store *project.OperationLogStore) error {
	logs, err := store.List()
	if err != nil {
		return err
	}
	if len(logs) == 0 {
		fmt.Println("No diagnostic logs found.")
		return nil
	}
	fmt.Printf("%-34s  %-20s  %-34s  %s\n", "LOG ID", "TIME (UTC)", "OPERATION", "COMMAND")
	for _, log := range logs {
		command := log.Command
		commandRunes := []rune(command)
		if len(commandRunes) > 72 {
			command = string(commandRunes[:69]) + "..."
		}
		fmt.Printf("%-34s  %-20s  %-34s  %s\n",
			log.ID,
			log.Time.UTC().Format("2006-01-02 15:04:05"),
			log.Operation,
			command,
		)
	}
	fmt.Println("View the newest log with `nexssops log latest`, or choose an ID with `nexssops log <log-id>`.")
	return nil
}

func showOperationLog(store *project.OperationLogStore, id string) error {
	entry, err := store.Read(id)
	if err != nil {
		return err
	}
	printOperationLog(entry)
	return nil
}

func printOperationLog(entry project.OperationLogEntry) {
	fmt.Printf("Log ID: %s\n", entry.ID)
	fmt.Printf("Time: %s\n", entry.Time.UTC().Format(time.RFC3339))
	fmt.Printf("Operation: %s\n", entry.Operation)
	fmt.Println("Result: failed")
	fmt.Println("Command:")
	fmt.Println(entry.Command)
	if entry.Error != "" {
		fmt.Println("Failure:")
		fmt.Println(entry.Error)
	}
	if entry.OutputOmittedReason != "" {
		fmt.Printf("Output note: %s\n", entry.OutputOmittedReason)
	}
	if entry.Stdout != "" {
		fmt.Println("Captured stdout:")
		fmt.Print(entry.Stdout)
		if !strings.HasSuffix(entry.Stdout, "\n") {
			fmt.Println()
		}
	}
	if entry.Stderr != "" {
		fmt.Println("Captured stderr / SSH diagnostics:")
		fmt.Print(entry.Stderr)
		if !strings.HasSuffix(entry.Stderr, "\n") {
			fmt.Println()
		}
	}
	if entry.Truncated {
		fmt.Println("Note: one or more fields were truncated to keep this log bounded.")
	}
}
