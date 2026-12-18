package project

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPostgresBackupServiceFileParsesConnectionStrings(t *testing.T) {
	tests := []struct {
		name string
		dsn  string
		want string
	}{
		{
			name: "URI",
			dsn:  "postgresql://backup_user:uri-secret@db.example:5432/app?sslmode=require&application_name=ops-backup",
			want: "[" + postgresBackupServiceName + "]\napplication_name=ops-backup\ndbname=app\nhost=db.example\npassword=uri-secret\nport=5432\nsslmode=require\nuser=backup_user\n",
		},
		{
			name: "libpq keyword DSN",
			dsn:  "host=db.example port=5432 dbname=app user=backup_user password='keyword secret' sslmode=require application_name='ops backup'",
			want: "[" + postgresBackupServiceName + "]\napplication_name=ops backup\ndbname=app\nhost=db.example\npassword=keyword secret\nport=5432\nsslmode=require\nuser=backup_user\n",
		},
		{
			name: "URI plus is not form-decoded",
			dsn:  "postgresql://db.example/app?application_name=ops+backup",
			want: "[" + postgresBackupServiceName + "]\napplication_name=ops+backup\ndbname=app\nhost=db.example\n",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := postgresBackupServiceFile(test.dsn)
			if err != nil {
				t.Fatalf("postgresBackupServiceFile() returned an error for %s", test.name)
			}
			defer clear(got)
			if string(got) != test.want {
				t.Errorf("service configuration did not preserve the %s connection parameters", test.name)
			}
		})
	}
}

func TestPostgresBackupServiceFileRejectsUnsafeDSNsWithoutEchoingThem(t *testing.T) {
	for _, dsn := range []string{
		"host=db.example password=secret-marker\n[unexpected]",
		"service=private-service-marker",
		"host=db.example password='unterminated-secret-marker",
	} {
		_, err := postgresBackupServiceFile(dsn)
		if err == nil {
			t.Fatal("postgresBackupServiceFile() accepted an unsupported connection string")
		}
		if strings.Contains(err.Error(), "secret-marker") || strings.Contains(err.Error(), "private-service-marker") {
			t.Error("connection string error exposed a private value")
		}
	}
	if _, err := postgresBackupServiceFile("password=" + strings.Repeat("x", 1013)); err == nil {
		t.Fatal("postgresBackupServiceFile() accepted an overlong service-file entry")
	}
}

func TestRunConfiguredPostgresBackupUsesPrivateServiceForURIAndKeywordDSNs(t *testing.T) {
	tests := []struct {
		name string
		dsn  string
		want string
	}{
		{
			name: "URI",
			dsn:  "postgresql://backup_user:uri-secret@db.example:5432/app?sslmode=require&application_name=ops-backup",
			want: "[" + postgresBackupServiceName + "]\napplication_name=ops-backup\ndbname=app\nhost=db.example\npassword=uri-secret\nport=5432\nsslmode=require\nuser=backup_user\n",
		},
		{
			name: "libpq keyword DSN",
			dsn:  "host=db.example port=5432 dbname=app user=backup_user password='keyword secret' sslmode=require application_name='ops backup'",
			want: "[" + postgresBackupServiceName + "]\napplication_name=ops backup\ndbname=app\nhost=db.example\npassword=keyword secret\nport=5432\nsslmode=require\nuser=backup_user\n",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			binDir := t.TempDir()
			captureDir := t.TempDir()
			psqlArgs := filepath.Join(captureDir, "psql-args")
			pgDumpArgs := filepath.Join(captureDir, "pg-dump-args")
			psqlService := filepath.Join(captureDir, "psql-service")
			pgDumpService := filepath.Join(captureDir, "pg-dump-service")
			t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("PSQL_ARGS_CAPTURE", psqlArgs)
			t.Setenv("PG_DUMP_ARGS_CAPTURE", pgDumpArgs)
			t.Setenv("PSQL_SERVICE_CAPTURE", psqlService)
			t.Setenv("PG_DUMP_SERVICE_CAPTURE", pgDumpService)
			t.Setenv("PGDATABASE", "ambient-database-marker")

			psqlScript := `#!/bin/sh
set -eu
case "$1" in --dbname=service=` + postgresBackupServiceName + `) ;; *) exit 70 ;; esac
[ "${PGDATABASE+x}" != x ] || exit 71
[ "${NEXSS_OPS_DATABASE_URL+x}" != x ] || exit 72
[ "${PGSERVICEFILE+x}" = x ] || exit 73
[ "$(stat -c '%a' "$PGSERVICEFILE")" = 600 ] || exit 74
printf '%s\n' "$@" > "$PSQL_ARGS_CAPTURE"
cat "$PGSERVICEFILE" > "$PSQL_SERVICE_CAPTURE"
printf '160000\n'
`
			pgDumpScript := `#!/bin/sh
set -eu
if [ "${1-}" = --version ]; then printf 'pg_dump (PostgreSQL) 16.1\n'; exit 0; fi
service_seen=false
output=
for argument do
  case "$argument" in
    --dbname=service=` + postgresBackupServiceName + `) service_seen=true ;;
    --file=*) output=${argument#--file=} ;;
    *uri-secret*|*keyword\ secret*) exit 75 ;;
  esac
done
[ "$service_seen" = true ] || exit 76
[ -n "$output" ] || exit 77
[ "${PGDATABASE+x}" != x ] || exit 78
[ "${NEXSS_OPS_DATABASE_URL+x}" != x ] || exit 79
[ "${PGSERVICEFILE+x}" = x ] || exit 80
[ "$(stat -c '%a' "$PGSERVICEFILE")" = 600 ] || exit 81
printf '%s\n' "$@" > "$PG_DUMP_ARGS_CAPTURE"
cat "$PGSERVICEFILE" > "$PG_DUMP_SERVICE_CAPTURE"
printf 'verified test dump' > "$output"
`
			for name, script := range map[string]string{
				"psql":       psqlScript,
				"pg_dump":    pgDumpScript,
				"pg_restore": "#!/bin/sh\nexit 0\n",
			} {
				if err := os.WriteFile(filepath.Join(binDir, name), []byte(script), 0o700); err != nil {
					t.Fatal(err)
				}
			}

			project := ProjectContext{Manifest: Manifest{OPS: OPSMetadata{Deployment: &DeploymentSpec{
				PostgresBackup: &PostgresBackupSpec{DatabaseEnv: "DATABASE_URL"},
			}}}}
			profile := VPSProfile{SSH: VPSSSHConfig{Host: "localhost", User: "tester", Port: 22}}
			binding := VPSProjectTarget{BackupRoot: filepath.Join(t.TempDir(), "backups")}
			driver := &VPSReleaseDriver{SSHPath: fakeBackupSSH(t)}
			err := driver.runConfiguredBackup(context.Background(), project, profile, binding, map[string]string{
				"DATABASE_URL": test.dsn,
			}, "activate", "20261218T122500Z-abcdefgh", "/srv/app/releases/20261218T122500Z-abcdefgh")
			if err != nil {
				t.Fatalf("runConfiguredBackup() failed for %s DSN: %v", test.name, err)
			}
			for _, argsPath := range []string{psqlArgs, pgDumpArgs} {
				args, err := os.ReadFile(argsPath)
				if err != nil {
					t.Fatalf("client argument capture missing for %s", test.name)
				}
				if strings.Contains(string(args), test.dsn) || strings.Contains(string(args), "uri-secret") || strings.Contains(string(args), "keyword secret") {
					t.Errorf("%s client arguments exposed connection credentials", test.name)
				}
			}
			for _, servicePath := range []string{psqlService, pgDumpService} {
				service, err := os.ReadFile(servicePath)
				if err != nil {
					t.Fatalf("private service configuration capture missing for %s", test.name)
				}
				if string(service) != test.want {
					t.Errorf("%s client did not receive the complete connection settings", test.name)
				}
			}
		})
	}
}
