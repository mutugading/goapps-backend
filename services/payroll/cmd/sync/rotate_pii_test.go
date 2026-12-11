package main

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/mutugading/goapps-backend/services/payroll/internal/cliutil"
)

// Test-only sentinels: if one of them shows up in usage/error output, a key leaked.
const (
	secOldKey  = "SENTINEL-old-key-aaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	secNewKey  = "SENTINEL-new-key-bbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	secOldHMAC = "SENTINEL-old-hmac-cccccccccccccccccccccccc"
	secNewHMAC = "SENTINEL-new-hmac-dddddddddddddddddddddddd"
	secDSN     = "postgres://owner:SENTINEL-dsn-pass@h/db"
)

func setRotateEnv(t *testing.T, vals map[string]string) {
	t.Helper()
	cliutil.Warn = io.Discard
	t.Cleanup(func() { cliutil.Warn = nil })
	for _, k := range []string{"PAYROLL_OWNER_DSN", "PAYROLL_PII_KEY_OLD", "PAYROLL_PII_KEY_NEW", "PAYROLL_PII_HMAC_KEY_OLD", "PAYROLL_PII_HMAC_KEY_NEW", "PAYROLL_PII_KEY", "PAYROLL_PII_HMAC_KEY"} {
		t.Setenv(k, vals[k])
	}
}

func assertNoSecrets(t *testing.T, label, text string) {
	t.Helper()
	if strings.Contains(text, "SENTINEL") {
		t.Fatalf("%s leaks a secret value: %s", label, text)
	}
}

func TestRotatePII_RequiredFlags(t *testing.T) {
	setRotateEnv(t, map[string]string{"PAYROLL_PII_KEY_OLD": secOldKey, "PAYROLL_PII_HMAC_KEY_OLD": secOldHMAC})
	var out bytes.Buffer
	_, err := parseRotatePII(nil, &out)
	if err == nil {
		t.Fatal("want error for missing -owner-dsn and -new-key")
	}
	for _, want := range []string{"-owner-dsn", "-new-key"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error should name %s: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "-old-key") {
		t.Errorf("old key is set from env, must not be reported missing: %v", err)
	}
	if !strings.Contains(out.String(), "-apply") {
		t.Errorf("usage should list flags: %s", out.String())
	}
	assertNoSecrets(t, "usage", out.String())
	assertNoSecrets(t, "error", err.Error())
}

func TestRotatePII_DefaultsDryRunAndReadsEnv(t *testing.T) {
	setRotateEnv(t, map[string]string{
		"PAYROLL_OWNER_DSN": secDSN, "PAYROLL_PII_KEY_OLD": secOldKey, "PAYROLL_PII_KEY_NEW": secNewKey,
		"PAYROLL_PII_HMAC_KEY_OLD": secOldHMAC, "PAYROLL_PII_HMAC_KEY_NEW": secNewHMAC,
	})
	var out bytes.Buffer
	a, err := parseRotatePII(nil, &out)
	if err != nil {
		t.Fatal(err)
	}
	if a.apply {
		t.Fatal("-apply must default to false (dry-run)")
	}
	if a.oldKey != secOldKey || a.newKey != secNewKey || a.oldHMAC != secOldHMAC || a.newHMAC != secNewHMAC || a.ownerDSN != secDSN {
		t.Fatalf("env values not picked up: %+v", a)
	}
	a, err = parseRotatePII([]string{"-apply", "-actor", "ops"}, &out)
	if err != nil || !a.apply || a.actor != "ops" {
		t.Fatalf("flags: %+v %v", a, err)
	}
}

func TestRotatePII_UsageDoesNotLeakEnvDefaults(t *testing.T) {
	setRotateEnv(t, map[string]string{
		"PAYROLL_OWNER_DSN": secDSN, "PAYROLL_PII_KEY_OLD": secOldKey, "PAYROLL_PII_KEY_NEW": secNewKey,
		"PAYROLL_PII_HMAC_KEY_OLD": secOldHMAC, "PAYROLL_PII_HMAC_KEY_NEW": secNewHMAC,
	})
	var out bytes.Buffer
	_, err := parseRotatePII([]string{"-h"}, &out)
	if err == nil {
		t.Fatal("-h should return flag.ErrHelp")
	}
	if !strings.Contains(out.String(), "PAYROLL_PII_KEY_NEW") {
		t.Errorf("usage should name the env vars: %s", out.String())
	}
	assertNoSecrets(t, "usage", out.String())
}

// Key rules are enforced by etl.RotatePII before any connection is opened, so no database is needed here.
func TestRotatePII_BadKeysErrorWithoutLeak(t *testing.T) {
	cases := map[string]map[string]string{
		"same old and new": {"PAYROLL_PII_KEY_OLD": secNewKey, "PAYROLL_PII_KEY_NEW": secNewKey},
		"short new key":    {"PAYROLL_PII_KEY_OLD": secOldKey, "PAYROLL_PII_KEY_NEW": "SENTINEL-short"},
		"unpaired hmac":    {"PAYROLL_PII_KEY_OLD": secOldKey, "PAYROLL_PII_KEY_NEW": secNewKey, "PAYROLL_PII_HMAC_KEY_OLD": secOldHMAC},
	}
	for name, env := range cases {
		t.Run(name, func(t *testing.T) {
			t.Setenv("APP_ENV", "production")
			env["PAYROLL_OWNER_DSN"] = "postgres://invalid.invalid/none"
			setRotateEnv(t, env)
			err := rotatePII(nil)
			if err == nil {
				t.Fatal("want a key validation error")
			}
			assertNoSecrets(t, "error", err.Error())
		})
	}
}

func TestVerifyPII_RequiredFlagsAndNoLeak(t *testing.T) {
	setRotateEnv(t, map[string]string{"PAYROLL_PII_HMAC_KEY": secNewHMAC})
	var out bytes.Buffer
	_, err := parseVerifyPII(nil, &out)
	if err == nil || !strings.Contains(err.Error(), "-owner-dsn") || !strings.Contains(err.Error(), "-key") {
		t.Fatalf("want error naming -owner-dsn and -key, got %v", err)
	}
	assertNoSecrets(t, "usage", out.String())
	assertNoSecrets(t, "error", err.Error())

	setRotateEnv(t, map[string]string{"PAYROLL_OWNER_DSN": secDSN, "PAYROLL_PII_KEY": secNewKey, "PAYROLL_PII_HMAC_KEY": secNewHMAC})
	a, err := parseVerifyPII(nil, &out)
	if err != nil || a.dsn != secDSN || a.key != secNewKey || a.hmacKey != secNewHMAC {
		t.Fatalf("env values: %+v %v", a, err)
	}
	setRotateEnv(t, map[string]string{"PAYROLL_PII_KEY": secNewKey})
	a, err = parseVerifyPII([]string{"-dsn", "postgres://x/y"}, &out)
	if err != nil || a.dsn != "postgres://x/y" {
		t.Fatalf("-dsn alias: %+v %v", a, err)
	}
}

func TestRotatePII_RegisteredCommands(t *testing.T) {
	for _, name := range []string{"rotate-pii", "verify-pii"} {
		if commands[name] == nil {
			t.Errorf("%s not registered", name)
		}
	}
}
