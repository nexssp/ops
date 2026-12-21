package project

import (
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func catalogSelections(providers ...string) []ProviderCatalogSelection {
	selections := make([]ProviderCatalogSelection, 0, len(providers))
	for _, provider := range providers {
		selections = append(selections, ProviderCatalogSelection{Provider: provider})
	}
	return selections
}

func prefixedCatalogSelection(provider, prefix string) ProviderCatalogSelection {
	return ProviderCatalogSelection{Provider: provider, Prefix: prefix}
}

func TestNormalizeCategoryProviderCatalog(t *testing.T) {
	manifest := Manifest{
		Project: ProjectMetadata{Name: "provider-catalog-sample"},
		OPS: OPSMetadata{
			Setup: SetupSpec{Catalog: ProviderCatalogSpec{
				"database":      catalogSelections("postgresql"),
				"login":         catalogSelections("google", "github", "facebook", "apple"),
				"payments":      catalogSelections("stripe", "paypal", "przelewy24"),
				"ai":            catalogSelections("ollama-cloud", "ollama-local", "deepseek", "openai-compatible", "openai-compatible", "gemini", "inception"),
				"email":         catalogSelections("resend", "smtp", "mailgun"),
				"security":      catalogSelections("turnstile"),
				"storage":       catalogSelections("local-storage", "s3-compatible", "nats-jetstream"),
				"observability": catalogSelections("openobserve"),
				"cache":         catalogSelections("redis"),
			}},
			Deployment: &DeploymentSpec{Environment: []EnvironmentBinding{{Name: "BASE_URL"}}},
		},
	}

	normalized, err := normalizeManifest(manifest)
	if err != nil {
		t.Fatalf("normalizeManifest() error = %v", err)
	}
	if len(normalized.OPS.Setup.Providers) != 24 {
		t.Fatalf("provider count = %d, want 24", len(normalized.OPS.Setup.Providers))
	}
	providers := make(map[string]Provider, len(normalized.OPS.Setup.Providers))
	for _, provider := range normalized.OPS.Setup.Providers {
		providers[provider.ID] = provider
	}
	postgres := providers["postgresql"]
	if postgres.ID != "postgresql" || postgres.Name != "PostgreSQL" || postgres.Purpose == "" || postgres.URL == "" || postgres.Category != "database" {
		t.Fatalf("provider metadata was not generated from OPS catalog: %+v", postgres)
	}
	for id, category := range map[string]string{
		"resend": "email", "smtp": "email", "turnstile": "security", "openobserve": "observability", "redis": "cache",
		"google": "login", "github": "login", "facebook": "login", "apple": "login", "stripe": "payments", "paypal": "payments", "przelewy24": "payments",
		"inception": "ai", "mailgun": "email",
	} {
		if providers[id].Category != category {
			t.Errorf("provider %q category = %q, want %q", id, providers[id].Category, category)
		}
	}
	for _, id := range []string{"openai_compatible_1", "openai_compatible_2"} {
		if providers[id].ID != id {
			t.Errorf("repeated OpenAI-compatible provider %q was not normalized: %+v", id, providers[id])
		}
	}

	if len(normalized.OPS.Setup.Settings) != 69 {
		t.Fatalf("generated setting count = %d, want 69", len(normalized.OPS.Setup.Settings))
	}
	settings := make(map[string]Setting, len(normalized.OPS.Setup.Settings))
	for _, setting := range normalized.OPS.Setup.Settings {
		settings[setting.ID] = setting
	}
	for _, id := range []string{"NEXSS_UP_GOOGLE_REDIRECT_URI"} {
		if _, exists := settings[id]; exists {
			t.Errorf("app-derived OAuth callback %q must remain project-owned", id)
		}
	}
	for _, id := range []string{
		"DATABASE_URL", "DB_MAX_CONNS", "DB_MAX_IDLE_CONNS", "DB_CONN_MAX_IDLE_TIME", "DB_CONN_MAX_LIFETIME",
		"GOOGLE_CLIENT_ID", "GOOGLE_CLIENT_SECRET", "GITHUB_CLIENT_ID", "GITHUB_CLIENT_SECRET",
		"FACEBOOK_CLIENT_ID", "FACEBOOK_CLIENT_SECRET", "APPLE_CLIENT_ID", "APPLE_TEAM_ID", "APPLE_KEY_ID", "APPLE_PRIVATE_KEY_BASE64", "APPLE_REDIRECT_URI",
		"STRIPE_PUBLIC_KEY", "STRIPE_SECRET_KEY", "STRIPE_WEBHOOK_SECRET", "SUBSCRIPTION_STRIPE_WEBHOOK_SECRET",
		"PAYPAL_CLIENT_ID", "PAYPAL_CLIENT_SECRET", "PAYPAL_SANDBOX_MODE", "PAYPAL_WEBHOOK_ID", "SUBSCRIPTION_PAYPAL_WEBHOOK_ID",
		"P24_MERCHANT_ID", "P24_POS_ID", "P24_REPORT_KEY", "P24_CRC_KEY", "P24_SANDBOX_MODE",
		"OLLAMA_CLOUD_API_KEY", "OLLAMA_CLOUD_MODEL", "OLLAMA_LOCAL_BASE_URL", "OLLAMA_LOCAL_MODEL",
		"DEEPSEEK_API_KEY", "DEEPSEEK_MODEL", "GEMINI_API_KEY", "GEMINI_MODEL", "INCEPTION_API_KEY",
		"OPENAI_COMPATIBLE_1_BASE_URL", "OPENAI_COMPATIBLE_1_API_KEY", "OPENAI_COMPATIBLE_1_MODEL",
		"OPENAI_COMPATIBLE_2_BASE_URL", "OPENAI_COMPATIBLE_2_API_KEY", "OPENAI_COMPATIBLE_2_MODEL",
		"RESEND_API_KEY", "MAILGUN_API_KEY", "MAILGUN_DOMAIN", "MAILGUN_ENDPOINT",
		"SMTP_HOST", "SMTP_PORT", "SMTP_ENCRYPTION", "SMTP_TIMEOUT", "SMTP_AUTH_MODE", "SMTP_USER", "SMTP_PASS",
		"TURNSTILE_SITE_KEY", "TURNSTILE_SECRET_KEY", "BLOB_STORE_LOCAL_BASE_URL", "REDIS_URL",
		"S3_ENDPOINT", "S3_REGION", "S3_BUCKET", "S3_ACCESS_KEY", "S3_SECRET_KEY", "S3_FORCE_PATH_STYLE",
		"NATS_URL", "NATS_BUCKET", "OTEL_AUTH",
	} {
		if _, exists := settings[id]; !exists {
			t.Errorf("catalog-generated setting %q is missing", id)
		}
	}
	for id, wantRequired := range map[string]bool{
		"DATABASE_URL": true, "REDIS_URL": true, "TURNSTILE_SITE_KEY": true, "TURNSTILE_SECRET_KEY": true,
		"SMTP_HOST": false, "SMTP_USER": false, "SMTP_PASS": false, "RESEND_API_KEY": false, "APPLE_REDIRECT_URI": false,
	} {
		if got := settings[id].Required; got != wantRequired {
			t.Errorf("setting %q Required = %t, want %t", id, got, wantRequired)
		}
	}
	if settings["APPLE_REDIRECT_URI"].Type != SettingURL || settings["APPLE_REDIRECT_URI"].Provider != "apple" {
		t.Errorf("Apple redirect setting = %+v, want optional URL owned by Apple provider", settings["APPLE_REDIRECT_URI"])
	}
	for id, wantSecret := range map[string]bool{
		"DATABASE_URL": true, "REDIS_URL": true, "GOOGLE_CLIENT_SECRET": true, "GITHUB_CLIENT_SECRET": true,
		"APPLE_PRIVATE_KEY_BASE64": true, "STRIPE_SECRET_KEY": true, "STRIPE_WEBHOOK_SECRET": true,
		"SUBSCRIPTION_STRIPE_WEBHOOK_SECRET": true, "INCEPTION_API_KEY": true, "MAILGUN_API_KEY": true,
		"P24_REPORT_KEY": true, "P24_CRC_KEY": true,
		"PAYPAL_CLIENT_SECRET": true, "OLLAMA_CLOUD_API_KEY": true, "DEEPSEEK_API_KEY": true,
		"GEMINI_API_KEY": true, "OPENAI_COMPATIBLE_1_API_KEY": true, "OPENAI_COMPATIBLE_2_API_KEY": true,
		"RESEND_API_KEY": true, "SMTP_USER": true, "SMTP_PASS": true, "TURNSTILE_SECRET_KEY": true,
		"S3_ACCESS_KEY": true, "S3_SECRET_KEY": true, "OTEL_AUTH": true,
		"FACEBOOK_CLIENT_ID": false, "FACEBOOK_CLIENT_SECRET": true, "STRIPE_PUBLIC_KEY": false,
		"PAYPAL_WEBHOOK_ID": false, "SUBSCRIPTION_PAYPAL_WEBHOOK_ID": false,
		"P24_MERCHANT_ID": false, "P24_POS_ID": false, "MAILGUN_DOMAIN": false, "MAILGUN_ENDPOINT": false,
		"OPENAI_COMPATIBLE_1_BASE_URL": false, "OPENAI_COMPATIBLE_2_BASE_URL": false,
	} {
		if got := settings[id].Secret; got != wantSecret {
			t.Errorf("setting %q Secret = %t, want %t", id, got, wantSecret)
		}
	}
	for id, wantDefault := range map[string]string{
		"DB_MAX_CONNS": "25", "DB_MAX_IDLE_CONNS": "5", "DB_CONN_MAX_IDLE_TIME": "5m",
		"DB_CONN_MAX_LIFETIME": "30m", "SMTP_PORT": "587", "SMTP_ENCRYPTION": "tls", "SMTP_TIMEOUT": "30",
		"MAILGUN_ENDPOINT": "api.mailgun.net", "OLLAMA_LOCAL_BASE_URL": "http://localhost:11434",
		"S3_REGION": "us-east-1", "S3_FORCE_PATH_STYLE": "false", "NATS_BUCKET": "nexss-blobs",
		"BLOB_STORE_LOCAL_BASE_URL": "/public/blobs",
	} {
		if got := settings[id].Default; got != wantDefault {
			t.Errorf("setting %q Default = %q, want %q", id, got, wantDefault)
		}
	}
	if settings["SMTP_USER"].Description == "" || settings["SMTP_PASS"].Description == "" {
		t.Fatal("SMTP field pairing guidance was not expanded from catalog conditional notes")
	}
	if got, want := settings["DATABASE_URL"].Example, "postgres://postgres_user:password@localhost:5432/postgres_db?sslmode=disable"; got != want {
		t.Errorf("PostgreSQL example placeholder = %q, want %q", got, want)
	}
	if settings["OPENAI_COMPATIBLE_1_API_KEY"].Provider != "openai_compatible_1" || settings["OPENAI_COMPATIBLE_2_API_KEY"].Provider != "openai_compatible_2" {
		t.Fatal("OpenAI-compatible endpoint fields do not reference distinct provider instances")
	}
	if len(normalized.OPS.Deployment.Environment) != 69 {
		t.Fatalf("runtime binding count = %d, want BASE_URL plus 68 generated runtime bindings", len(normalized.OPS.Deployment.Environment))
	}
	for _, binding := range normalized.OPS.Deployment.Environment {
		if binding.Name != binding.Setting {
			t.Errorf("runtime binding = %+v, want identical name and setting", binding)
		}
		if binding.Setting == "OTEL_AUTH" {
			t.Fatal("OpenObserve auth setting was bound to the application runtime environment")
		}
	}

	again, err := normalizeManifest(normalized)
	if err != nil {
		t.Fatalf("second normalizeManifest() error = %v", err)
	}
	if !reflect.DeepEqual(again, normalized) {
		t.Fatal("normalization is not idempotent")
	}
}

func TestNormalizeCatalogPrefixesEveryProviderFieldAndEnvironmentName(t *testing.T) {
	manifest := Manifest{OPS: OPSMetadata{
		Setup: SetupSpec{
			Catalog: ProviderCatalogSpec{
				"database": {catalogSelections("postgresql")[0], prefixedCatalogSelection("postgresql", "AUTH_"), prefixedCatalogSelection("postgresql", "PRODUCTS_")},
				"cache":    {prefixedCatalogSelection("redis", "SESSIONS_"), prefixedCatalogSelection("redis", "RATE_LIMIT_")},
			},
			Defaults: map[string]string{"AUTH_DB_MAX_CONNS": "40"},
		},
		Deployment: &DeploymentSpec{},
	}}
	normalized, err := normalizeManifest(manifest)
	if err != nil {
		t.Fatalf("normalizeManifest() error = %v", err)
	}

	wantProviderIDs := []string{"postgresql", "postgresql_auth", "postgresql_products", "redis_sessions", "redis_rate_limit"}
	providers := make(map[string]bool, len(normalized.OPS.Setup.Providers))
	for _, provider := range normalized.OPS.Setup.Providers {
		providers[provider.ID] = true
	}
	for _, id := range wantProviderIDs {
		if !providers[id] {
			t.Errorf("generated provider %q is missing; got %#v", id, normalized.OPS.Setup.Providers)
		}
	}

	settings := make(map[string]Setting, len(normalized.OPS.Setup.Settings))
	for _, setting := range normalized.OPS.Setup.Settings {
		settings[setting.ID] = setting
	}
	for _, id := range []string{
		"DATABASE_URL", "AUTH_DATABASE_URL", "AUTH_DB_MAX_CONNS", "PRODUCTS_DATABASE_URL", "PRODUCTS_DB_CONN_MAX_LIFETIME",
		"SESSIONS_REDIS_URL", "RATE_LIMIT_REDIS_URL",
	} {
		if _, exists := settings[id]; !exists {
			t.Errorf("prefixed setting %q is missing", id)
		}
	}
	if settings["AUTH_DATABASE_URL"].Provider != "postgresql_auth" || settings["RATE_LIMIT_REDIS_URL"].Provider != "redis_rate_limit" {
		t.Errorf("prefixed settings have incorrect provider ownership: AUTH=%q RATE_LIMIT=%q", settings["AUTH_DATABASE_URL"].Provider, settings["RATE_LIMIT_REDIS_URL"].Provider)
	}
	if got := settings["AUTH_DB_MAX_CONNS"].Default; got != "40" {
		t.Errorf("prefixed setting default = %q, want %q", got, "40")
	}
	if !settings["SESSIONS_REDIS_URL"].Required || !settings["SESSIONS_REDIS_URL"].Secret {
		t.Errorf("prefixed Redis URL lost required/secret metadata: %+v", settings["SESSIONS_REDIS_URL"])
	}
	bindings := make(map[string]string, len(normalized.OPS.Deployment.Environment))
	for _, binding := range normalized.OPS.Deployment.Environment {
		bindings[binding.Name] = binding.Setting
	}
	for _, id := range []string{"DATABASE_URL", "AUTH_DATABASE_URL", "PRODUCTS_DATABASE_URL", "SESSIONS_REDIS_URL", "RATE_LIMIT_REDIS_URL"} {
		if got := bindings[id]; got != id {
			t.Errorf("runtime binding %q maps to %q, want identical setting name", id, got)
		}
	}
}

func TestNormalizeCatalogPrefixIsGenericForGoogleAndOpenAICompatible(t *testing.T) {
	manifest := Manifest{OPS: OPSMetadata{Setup: SetupSpec{Catalog: ProviderCatalogSpec{
		"login": {prefixedCatalogSelection("google", "CUSTOMER_")},
		"ai":    {prefixedCatalogSelection("openai-compatible", "PRIMARY_")},
	}}}}
	normalized, err := normalizeManifest(manifest)
	if err != nil {
		t.Fatalf("normalizeManifest() error = %v", err)
	}
	settings := make(map[string]Setting, len(normalized.OPS.Setup.Settings))
	for _, setting := range normalized.OPS.Setup.Settings {
		settings[setting.ID] = setting
	}
	for id, providerID := range map[string]string{
		"CUSTOMER_GOOGLE_CLIENT_ID":          "google_customer",
		"CUSTOMER_GOOGLE_CLIENT_SECRET":      "google_customer",
		"PRIMARY_OPENAI_COMPATIBLE_BASE_URL": "openai_compatible_primary",
		"PRIMARY_OPENAI_COMPATIBLE_API_KEY":  "openai_compatible_primary",
		"PRIMARY_OPENAI_COMPATIBLE_MODEL":    "openai_compatible_primary",
	} {
		if got := settings[id].Provider; got != providerID {
			t.Errorf("setting %q provider = %q, want %q", id, got, providerID)
		}
	}
}

func TestNormalizeCatalogRejectsDuplicateAndInvalidPrefixes(t *testing.T) {
	duplicate := Manifest{OPS: OPSMetadata{Setup: SetupSpec{Catalog: ProviderCatalogSpec{
		"database": {prefixedCatalogSelection("postgresql", "AUTH_"), prefixedCatalogSelection("postgresql", "AUTH_")},
	}}}}
	if _, err := normalizeManifest(duplicate); err == nil || !strings.Contains(err.Error(), "duplicate provider instance") {
		t.Fatalf("normalizeManifest(duplicate prefix) error = %v, want duplicate provider selection error", err)
	}

	for _, prefix := range []string{"AUTH", "_AUTH_", "AUTH__", "1AUTH_", "AUTH-", "AUTH__DB_"} {
		t.Run(prefix, func(t *testing.T) {
			manifest := Manifest{OPS: OPSMetadata{Setup: SetupSpec{Catalog: ProviderCatalogSpec{
				"cache": {prefixedCatalogSelection("redis", prefix)},
			}}}}
			if _, err := normalizeManifest(manifest); err == nil || !strings.Contains(err.Error(), "prefix") {
				t.Fatalf("normalizeManifest(prefix=%q) error = %v, want invalid prefix error", prefix, err)
			}
		})
	}
}

func TestProviderCatalogSelectionYAMLAcceptsScalarsAndStrictMappings(t *testing.T) {
	var scalar ProviderCatalogSelection
	if err := yaml.Unmarshal([]byte("postgresql"), &scalar); err != nil {
		t.Fatalf("unmarshal legacy scalar: %v", err)
	}
	if scalar != (ProviderCatalogSelection{Provider: "postgresql"}) {
		t.Fatalf("legacy scalar selection = %+v", scalar)
	}

	var mapping ProviderCatalogSelection
	if err := yaml.Unmarshal([]byte("provider: postgresql\nprefix: AUTH_\n"), &mapping); err != nil {
		t.Fatalf("unmarshal prefixed mapping: %v", err)
	}
	if mapping != (ProviderCatalogSelection{Provider: "postgresql", Prefix: "AUTH_"}) {
		t.Fatalf("prefixed mapping selection = %+v", mapping)
	}

	for _, input := range []string{
		"provider: redis\ninstance: sessions\n",
		"provider: redis\nextra: value\n",
		"provider: redis\nprefix: FIRST_\nprefix: SECOND_\n",
		"prefix: AUTH_\n",
		"provider: true\n",
	} {
		t.Run(strings.ReplaceAll(strings.TrimSpace(input), "\n", "/"), func(t *testing.T) {
			var selection ProviderCatalogSelection
			if err := yaml.Unmarshal([]byte(input), &selection); err == nil {
				t.Fatalf("unmarshal selection %q unexpectedly succeeded: %+v", input, selection)
			}
		})
	}
}

func TestNormalizeProviderCatalogCanSkipRuntimeEnvironmentBindings(t *testing.T) {
	environmentFromCatalog := false
	manifest := Manifest{
		Project: ProjectMetadata{Name: "custom-environment-layout"},
		OPS: OPSMetadata{
			Setup: SetupSpec{Catalog: ProviderCatalogSpec{"login": catalogSelections("google")}},
			Deployment: &DeploymentSpec{
				EnvironmentFromCatalog: &environmentFromCatalog,
				Environment:            []EnvironmentBinding{{Name: "APP_ENV", Setting: "APP_ENV"}},
			},
		},
	}

	normalized, err := normalizeManifest(manifest)
	if err != nil {
		t.Fatalf("normalizeManifest() error = %v", err)
	}
	if len(normalized.OPS.Setup.Settings) != 2 {
		t.Fatalf("catalog setup setting count = %d, want 2", len(normalized.OPS.Setup.Settings))
	}
	if len(normalized.OPS.Deployment.Environment) != 1 || normalized.OPS.Deployment.Environment[0] != (EnvironmentBinding{Name: "APP_ENV", Setting: "APP_ENV"}) {
		t.Fatalf("runtime bindings = %#v, want only the explicitly declared APP_ENV binding", normalized.OPS.Deployment.Environment)
	}
}

func TestOpenObserveAuthSettingIsExcludedFromInferenceAndExplicitBindings(t *testing.T) {
	manifest := Manifest{
		Project: ProjectMetadata{Name: "openobserve-auth"},
		OPS: OPSMetadata{
			Version: ManifestVersion,
			Adapter: "vps",
			Setup:   SetupSpec{Catalog: ProviderCatalogSpec{"observability": catalogSelections("openobserve")}},
			Deployment: &DeploymentSpec{
				Version:                 DeploymentSchemaVersion,
				Driver:                  "vps",
				Profile:                 "production",
				EnvironmentFromSettings: true,
				Observability:           OpenObserveSpec{Provider: "openobserve", AuthSecretSetting: "OTEL_AUTH", BestEffort: true},
			},
		},
	}

	normalized, err := normalizeManifest(manifest)
	if err != nil {
		t.Fatalf("normalizeManifest() error = %v", err)
	}
	for _, binding := range normalized.OPS.Deployment.Environment {
		if binding.Setting == "OTEL_AUTH" {
			t.Fatal("inferred OpenObserve auth setting was exposed to the runtime")
		}
	}

	manifest.OPS.Deployment.Environment = []EnvironmentBinding{{Name: "OTEL_AUTH", Setting: "OTEL_AUTH"}}
	if _, err := normalizeManifest(manifest); err == nil || !strings.Contains(err.Error(), "must not be bound to the runtime environment") {
		t.Fatalf("normalizeManifest(explicit OTEL_AUTH) error = %v, want unsafe binding rejected", err)
	}
}

func TestEnvironmentInferenceExcludesOPSControlSecrets(t *testing.T) {
	manifest := Manifest{
		Project: ProjectMetadata{Name: "control-secrets"},
		OPS: OPSMetadata{
			Setup: SetupSpec{Settings: []Setting{
				{ID: "REDIS_ADMIN", Secret: true},
				{ID: "GITHUB_RELEASE_TOKEN", Secret: true},
				{ID: "APP_SECRET", Secret: true},
			}},
			Deployment: &DeploymentSpec{
				EnvironmentFromSettings: true,
				Artifact:                ArtifactSpec{GitHubRelease: &GitHubReleaseSourceSpec{TokenSetting: "GITHUB_RELEASE_TOKEN"}},
				RedisACL:                &RedisACLSpec{AdminSecretSetting: "REDIS_ADMIN"},
			},
		},
	}

	normalized, err := normalizeManifest(manifest)
	if err != nil {
		t.Fatalf("normalizeManifest() error = %v", err)
	}
	got := make(map[string]bool, len(normalized.OPS.Deployment.Environment))
	for _, binding := range normalized.OPS.Deployment.Environment {
		got[binding.Setting] = true
	}
	if !reflect.DeepEqual(got, map[string]bool{"APP_SECRET": true}) {
		t.Fatalf("inferred bindings = %#v, want only app secret", got)
	}

	for _, settingID := range []string{"REDIS_ADMIN", "GITHUB_RELEASE_TOKEN"} {
		manifest.OPS.Deployment.Environment = []EnvironmentBinding{{Name: settingID, Setting: settingID}}
		if _, err := normalizeManifest(manifest); err == nil || !strings.Contains(err.Error(), "must not be bound to the runtime environment") {
			t.Errorf("normalizeManifest(%s) error = %v, want setup-only secret rejected", settingID, err)
		}
	}
}

func TestBuiltinProviderCatalogIncludesProviderOwnedFields(t *testing.T) {
	catalog, err := builtinProviderCatalog()
	if err != nil {
		t.Fatalf("builtinProviderCatalog() error = %v", err)
	}
	for id, category := range map[string]string{
		"resend": "email", "smtp": "email", "mailgun": "email", "turnstile": "security", "postgresql": "database",
		"google": "login", "stripe": "payments", "paypal": "payments", "przelewy24": "payments", "openai-compatible": "ai", "ollama-cloud": "ai",
		"ollama-local": "ai", "deepseek": "ai", "gemini": "ai", "inception": "ai", "openobserve": "observability",
	} {
		if got := catalog[id].Category; got != category {
			t.Errorf("catalog provider %q category = %q, want %q", id, got, category)
		}
		if catalog[id].Purpose == "" || catalog[id].DocsURL == "" {
			t.Errorf("catalog provider %q is missing purpose or documentation URL", id)
		}
	}
	for providerID, fieldID := range map[string]string{
		"turnstile": "TURNSTILE_SITE_KEY", "resend": "RESEND_API_KEY", "smtp": "SMTP_ENCRYPTION",
		"postgresql": "DATABASE_URL", "openobserve": "OTEL_AUTH", "inception": "INCEPTION_API_KEY",
		"mailgun": "MAILGUN_API_KEY", "stripe": "STRIPE_PUBLIC_KEY", "paypal": "PAYPAL_SANDBOX_MODE", "przelewy24": "P24_CRC_KEY",
		"redis": "REDIS_URL",
	} {
		found := false
		for _, field := range catalog[providerID].Fields {
			if field.Name == fieldID {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("catalog provider %q does not own standard field %q", providerID, fieldID)
		}
	}
}

func TestProviderCatalogListAndInfoUseEmbeddedDefinitions(t *testing.T) {
	entries, err := ListProviderCatalog()
	if err != nil {
		t.Fatalf("ListProviderCatalog() error = %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("ListProviderCatalog() returned no providers")
	}
	for index, entry := range entries {
		if entry.Name == "" || entry.Purpose == "" || entry.DocsURL == "" {
			t.Errorf("catalog entry %q is missing display metadata", entry.ID)
		}
		if index > 0 {
			previous := entries[index-1]
			if previous.Category > entry.Category || previous.Category == entry.Category && previous.ID > entry.ID {
				t.Fatalf("catalog list is not sorted: %q precedes %q", previous.Category+"/"+previous.ID, entry.Category+"/"+entry.ID)
			}
		}
	}

	turnstile, err := LookupProviderCatalog("security", "turnstile")
	if err != nil {
		t.Fatalf("LookupProviderCatalog() error = %v", err)
	}
	if turnstile.Name != "Cloudflare Turnstile" || len(turnstile.Fields) != 2 || turnstile.Fields[0].Name != "TURNSTILE_SITE_KEY" || !turnstile.Fields[0].Required || !turnstile.Fields[1].Secret {
		t.Fatalf("unexpected Turnstile catalog details: %+v", turnstile)
	}
	if _, err := LookupProviderCatalog("email", "turnstile"); err == nil {
		t.Fatal("LookupProviderCatalog() accepted a provider under the wrong category")
	}

	openAICompatible, err := LookupProviderCatalog("ai", "openai-compatible")
	if err != nil {
		t.Fatalf("LookupProviderCatalog(openai-compatible) error = %v", err)
	}
	if len(openAICompatible.Fields) != 3 || openAICompatible.Fields[0].Name != "OPENAI_COMPATIBLE_BASE_URL" {
		t.Fatalf("unexpected OpenAI-compatible catalog details: %+v", openAICompatible)
	}
	redis, err := LookupProviderCatalog("cache", "redis")
	if err != nil {
		t.Fatalf("LookupProviderCatalog(redis) error = %v", err)
	}
	if len(redis.Fields) != 1 || redis.Fields[0].Name != "REDIS_URL" || !redis.Fields[0].Required || !redis.Fields[0].Secret {
		t.Fatalf("unexpected Redis catalog details: %+v", redis)
	}
}

func TestNormalizeManifestInfersIdenticalEnvironmentBindings(t *testing.T) {
	manifest := Manifest{OPS: OPSMetadata{Deployment: &DeploymentSpec{
		Environment:      []EnvironmentBinding{{Name: "DATABASE_URL"}, {Setting: "LOG_LEVEL"}},
		BuildEnvironment: []BuildEnvironmentBinding{{Name: "PUBLIC_ORIGIN"}, {Setting: "PUBLIC_TOKEN"}},
	}}}
	normalized, err := normalizeManifest(manifest)
	if err != nil {
		t.Fatalf("normalizeManifest() error = %v", err)
	}
	for _, binding := range normalized.OPS.Deployment.Environment {
		if binding.Name != binding.Setting {
			t.Errorf("runtime binding = %+v, want inferred identical names", binding)
		}
	}
	for _, binding := range normalized.OPS.Deployment.BuildEnvironment {
		if binding.Name != binding.Setting {
			t.Errorf("build binding = %+v, want inferred identical names", binding)
		}
	}
}

func TestNormalizeManifestInfersRuntimeEnvironmentFromSettings(t *testing.T) {
	manifest := Manifest{
		Project: ProjectMetadata{Name: "environment-inference"},
		OPS: OPSMetadata{
			Setup: SetupSpec{
				Catalog: ProviderCatalogSpec{"login": catalogSelections("google")},
				Settings: []Setting{
					{ID: "DATABASE_URL"},
					{ID: "SETUP_ONLY"},
					{ID: "PUBLIC_ORIGIN"},
				},
			},
			Deployment: &DeploymentSpec{
				EnvironmentFromSettings: true,
				EnvironmentExclude:      []string{"SETUP_ONLY"},
				Environment:             []EnvironmentBinding{{Name: "PUBLIC_URL", Setting: "PUBLIC_ORIGIN"}},
			},
		},
	}

	normalized, err := normalizeManifest(manifest)
	if err != nil {
		t.Fatalf("normalizeManifest() error = %v", err)
	}
	got := make(map[string]string, len(normalized.OPS.Deployment.Environment))
	for _, binding := range normalized.OPS.Deployment.Environment {
		got[binding.Name] = binding.Setting
	}
	want := map[string]string{
		"PUBLIC_URL":           "PUBLIC_ORIGIN",
		"DATABASE_URL":         "DATABASE_URL",
		"SETUP_ONLY":           "SETUP_ONLY",
		"GOOGLE_CLIENT_ID":     "GOOGLE_CLIENT_ID",
		"GOOGLE_CLIENT_SECRET": "GOOGLE_CLIENT_SECRET",
	}
	delete(want, "SETUP_ONLY")
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("runtime bindings = %#v, want %#v", got, want)
	}
	again, err := normalizeManifest(normalized)
	if err != nil {
		t.Fatalf("second normalizeManifest() error = %v", err)
	}
	if !reflect.DeepEqual(again, normalized) {
		t.Fatal("environment inference normalization is not idempotent")
	}
}

func TestNormalizeManifestValidatesEnvironmentExclusions(t *testing.T) {
	for _, test := range []struct {
		name       string
		inference  bool
		exclusions []string
		want       string
	}{
		{name: "unknown setting", inference: true, exclusions: []string{"MISSING"}, want: "unknown setup setting"},
		{name: "duplicate setting", inference: true, exclusions: []string{"SETUP_ONLY", "SETUP_ONLY"}, want: "duplicate setting"},
		{name: "requires inference", exclusions: []string{"SETUP_ONLY"}, want: "requires environment_from_settings"},
	} {
		t.Run(test.name, func(t *testing.T) {
			manifest := Manifest{
				Project: ProjectMetadata{Name: "environment-exclusion"},
				OPS: OPSMetadata{
					Setup: SetupSpec{Settings: []Setting{{ID: "SETUP_ONLY"}}},
					Deployment: &DeploymentSpec{
						EnvironmentFromSettings: test.inference,
						EnvironmentExclude:      test.exclusions,
					},
				},
			}
			_, err := normalizeManifest(manifest)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("normalizeManifest() error = %v, want substring %q", err, test.want)
			}
		})
	}
}

func TestNormalizeManifestInfersSettingLabelFromID(t *testing.T) {
	manifest := validManifest()
	manifest.OPS.Setup.Settings[0].Label = ""
	normalized, err := normalizeManifest(manifest)
	if err != nil {
		t.Fatalf("normalizeManifest() error = %v", err)
	}
	if got, want := normalized.OPS.Setup.Settings[0].Label, normalized.OPS.Setup.Settings[0].ID; got != want {
		t.Fatalf("inferred label = %q, want setting ID %q", got, want)
	}
	if manifest.OPS.Setup.Settings[0].Label != "" {
		t.Fatal("normalization mutated the input manifest")
	}
	if err := Validate(manifest); err != nil {
		t.Fatalf("Validate() error = %v, want omitted label accepted", err)
	}
}

func TestNormalizeManifestMergesCatalogWithInferredRuntimeBinding(t *testing.T) {
	manifest := Manifest{OPS: OPSMetadata{
		Setup:      SetupSpec{Catalog: ProviderCatalogSpec{"login": catalogSelections("google")}},
		Deployment: &DeploymentSpec{Environment: []EnvironmentBinding{{Name: "GOOGLE_CLIENT_ID"}}},
	}}
	normalized, err := normalizeManifest(manifest)
	if err != nil {
		t.Fatalf("normalizeManifest() error = %v", err)
	}
	if len(normalized.OPS.Deployment.Environment) != 2 {
		t.Fatalf("runtime binding count = %d, want existing client ID plus generated client secret", len(normalized.OPS.Deployment.Environment))
	}
	for _, binding := range normalized.OPS.Deployment.Environment {
		if binding.Name != binding.Setting {
			t.Errorf("runtime binding = %+v, want identical names", binding)
		}
	}
}

func TestNormalizeProviderDefaultOverrides(t *testing.T) {
	manifest := Manifest{
		Project: ProjectMetadata{Name: "sample"},
		OPS: OPSMetadata{
			Version: ManifestVersion,
			Adapter: "sample",
			Setup: SetupSpec{
				Catalog:  ProviderCatalogSpec{"database": catalogSelections("postgresql")},
				Defaults: map[string]string{"DB_MAX_CONNS": "50"},
			},
		},
	}
	normalized, err := normalizeManifest(manifest)
	if err != nil {
		t.Fatalf("normalizeManifest() error = %v", err)
	}
	settings := make(map[string]Setting, len(normalized.OPS.Setup.Settings))
	for _, setting := range normalized.OPS.Setup.Settings {
		settings[setting.ID] = setting
	}
	if settings["DB_MAX_CONNS"].Default != "50" || settings["DB_MAX_IDLE_CONNS"].Default != "5" {
		t.Fatalf("project default override changed unexpected settings: DB_MAX_CONNS=%q DB_MAX_IDLE_CONNS=%q", settings["DB_MAX_CONNS"].Default, settings["DB_MAX_IDLE_CONNS"].Default)
	}
	again, err := normalizeManifest(normalized)
	if err != nil || !reflect.DeepEqual(again, normalized) {
		t.Fatalf("provider default override normalization is not idempotent: error=%v", err)
	}
	if err := Validate(manifest); err != nil {
		t.Fatalf("Validate() error = %v, want valid provider default override", err)
	}

	for name, defaults := range map[string]map[string]string{
		"unknown field": {"MISSING": "value"},
		"secret field":  {"DATABASE_URL": "postgres://example/db"},
		"invalid type":  {"DB_MAX_CONNS": "many"},
	} {
		t.Run(name, func(t *testing.T) {
			candidate := Manifest{OPS: OPSMetadata{Setup: SetupSpec{
				Catalog:  ProviderCatalogSpec{"database": catalogSelections("postgresql")},
				Defaults: defaults,
			}}}
			if _, err := normalizeManifest(candidate); err == nil {
				t.Fatal("normalizeManifest() unexpectedly accepted invalid project defaults")
			}
		})
	}
}

func TestNormalizeBuiltinProviderCatalogRejectsInvalidSelections(t *testing.T) {
	tests := []struct {
		name          string
		catalog       ProviderCatalogSpec
		settings      []Setting
		wantSubstring string
	}{
		{name: "unknown provider", catalog: ProviderCatalogSpec{"login": catalogSelections("microsoft")}, wantSubstring: "unknown provider"},
		{name: "wrong category", catalog: ProviderCatalogSpec{"login": catalogSelections("paypal")}, wantSubstring: "unknown provider"},
		{name: "duplicate provider prefix", catalog: ProviderCatalogSpec{"login": {prefixedCatalogSelection("google", "WORK_"), prefixedCatalogSelection("google", "WORK_")}}, wantSubstring: "duplicate provider instance"},
		{
			name:          "conflicting generated setting",
			catalog:       ProviderCatalogSpec{"login": catalogSelections("google")},
			settings:      []Setting{{ID: "GOOGLE_CLIENT_ID", Label: "Google ID", Type: SettingString}},
			wantSubstring: "conflicts with project setting",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			manifest := Manifest{OPS: OPSMetadata{Setup: SetupSpec{Catalog: test.catalog, Settings: test.settings}}}
			_, err := normalizeBuiltinProviders(manifest)
			if err == nil || !strings.Contains(err.Error(), test.wantSubstring) {
				t.Fatalf("normalizeBuiltinProviders() error = %v, want %q", err, test.wantSubstring)
			}
		})
	}
}
