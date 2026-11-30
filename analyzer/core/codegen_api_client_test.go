package core

import (
	"strconv"
	"strings"
	"testing"

	"github.com/nexssp/kernel/xerr"
)

func TestGeneratedClientHasNoAuthenticationPreset(t *testing.T) {
	generated := string(generateClientFile())
	for _, forbidden := range []string{
		"localStorage",
		"access_token",
		"refresh_token",
		"/auth/refresh",
		"Authorization: Bearer",
		"credentials: \"include\"",
	} {
		if strings.Contains(generated, forbidden) {
			t.Errorf("generated client contains authentication preset %q", forbidden)
		}
	}
	if got := strings.Count(generated, `credentials: credentials ?? "omit"`); got != 4 {
		t.Errorf("default JSON, multipart, blob, and stream fetchers must omit credentials; got %d defaults", got)
	}
	for _, expected := range []string{
		"headers?: HeadersInit",
		"credentials?: RequestCredentials",
		"export function setFetcher(fn: Fetcher)",
		"export function setStreamFetcher(fn: NDJSONStreamFetcher)",
	} {
		if !strings.Contains(generated, expected) {
			t.Errorf("generated client is missing generic transport feature %q", expected)
		}
	}
}

func TestGeneratedClientEmitsNDJSONStreamTransportAndRawErrors(t *testing.T) {
	generated := string(generateClientFile())
	for _, expected := range []string{
		"export interface ErrorResponse {",
		"constructor(public status: number, public data: unknown, fallbackMessage = \"Request failed\")",
		"return message;",
		"export type NDJSONStreamOptions<T>",
		"signal?: AbortSignal;",
		"const decoder = new TextDecoder();",
		"buffered.split(\"\\n\")",
		"reader.cancel(error)",
		"export function setStreamFetcher(fn: NDJSONStreamFetcher)",
	} {
		if !strings.Contains(generated, expected) {
			t.Errorf("generated client is missing stream/error behavior %q", expected)
		}
	}
	for _, forbidden := range []string{"parseError(", "export interface AppError"} {
		if strings.Contains(generated, forbidden) {
			t.Errorf("generated client normalizes public API error payloads via %q", forbidden)
		}
	}
}

func TestGeneratedClientErrorKindsMatchKernelCanonicalKinds(t *testing.T) {
	const enumPrefix = "export enum ErrorKind {\n"
	generated := string(generateClientFile())
	start := strings.Index(generated, enumPrefix)
	if start < 0 {
		t.Fatal("generated client is missing ErrorKind enum")
	}
	start += len(enumPrefix)
	end := strings.Index(generated[start:], "\n}\n")
	if end < 0 {
		t.Fatal("generated ErrorKind enum is not closed")
	}

	var got []string
	for _, line := range strings.Split(generated[start:start+end], "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		_, encoded, ok := strings.Cut(line, " = ")
		if !ok {
			t.Fatalf("malformed generated ErrorKind entry %q", line)
		}
		kind, err := strconv.Unquote(strings.TrimSuffix(encoded, ","))
		if err != nil {
			t.Fatalf("decode generated ErrorKind entry %q: %v", line, err)
		}
		got = append(got, kind)
	}

	want := xerr.AllKinds()
	if len(want) != 17 {
		t.Fatalf("xerr.AllKinds() contains %d kinds, want the current 17-kind contract", len(want))
	}
	if len(got) != len(want) {
		t.Fatalf("generated ErrorKind contains %d values, want %d: %v", len(got), len(want), got)
	}
	for i, kind := range want {
		if got[i] != string(kind) {
			t.Errorf("generated ErrorKind[%d] = %q, want xerr.AllKinds()[%d] = %q", i, got[i], i, kind)
		}
	}
}
