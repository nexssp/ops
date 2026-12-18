package project

import (
	"strings"
	"testing"
)

func TestGenerateSettingValueProducesConfiguredHexBytes(t *testing.T) {
	setting := Setting{
		ID:      "BACKUP_KEY",
		Label:   "Backup key",
		Type:    SettingString,
		Secret:  true,
		Pattern: `^[0-9a-f]{64}$`,
		Generate: &SettingGenerator{
			Encoding: "hex",
			Bytes:    32,
		},
	}

	first, err := generateSettingValue(setting)
	if err != nil {
		t.Fatalf("generateSettingValue() error = %v", err)
	}
	if len(first) != 64 {
		t.Fatalf("generated key length = %d, want 64 hex characters", len(first))
	}
	if err := ValidateValue(setting, first); err != nil {
		t.Fatalf("generated key failed setting validation: %v", err)
	}
	second, err := generateSettingValue(setting)
	if err != nil {
		t.Fatalf("second generateSettingValue() error = %v", err)
	}
	if first == second {
		t.Fatal("consecutive generated keys unexpectedly match")
	}
}

func TestGenerateSettingValueRequiresExplicitSecretGenerator(t *testing.T) {
	if _, err := generateSettingValue(Setting{ID: "VALUE", Type: SettingString}); err == nil {
		t.Fatal("generateSettingValue() succeeded without explicit generator metadata")
	}
}

func TestValidateValuePatternRejectsMismatchedValueWithoutEchoingIt(t *testing.T) {
	secret := "this-is-not-a-hex-key"
	err := ValidateValue(Setting{
		ID:      "BACKUP_KEY",
		Label:   "Backup key",
		Type:    SettingString,
		Secret:  true,
		Pattern: `^[0-9a-f]{64}$`,
	}, secret)
	if err == nil {
		t.Fatal("ValidateValue() accepted a value that does not match the format")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("validation error exposed the secret value: %v", err)
	}
}
