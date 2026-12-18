package project

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
)

func generateSettingValue(setting Setting) (string, error) {
	generator := setting.Generate
	if generator == nil || !setting.Secret || setting.Type != SettingString {
		return "", fmt.Errorf("setting %q does not declare a secret string generator", setting.ID)
	}
	if generator.Encoding != "hex" || generator.Bytes < 16 || generator.Bytes > 1024 {
		return "", fmt.Errorf("setting %q has an invalid generator configuration", setting.ID)
	}

	raw := make([]byte, generator.Bytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate secret setting %q: secure random source failed", setting.ID)
	}
	defer clear(raw)

	return hex.EncodeToString(raw), nil
}
