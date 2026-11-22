package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"
)

func loginTestProfiles(t *testing.T) *ProfileService {
	t.Helper()
	m, err := newProfileService(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var key string
	m.loginVault = &profileLoginVault{root: m.root, getKey: func(string, string) (string, error) {
		if key == "" {
			return "", keyring.ErrNotFound
		}
		return key, nil
	}, setKey: func(_, _, value string) error { key = value; return nil }}
	return m
}

func TestProfileLoginEncryptedPersistentAndPrivate(t *testing.T) {
	m := loginTestProfiles(t)
	p, err := m.CreateProfileWithLogin("Business", " user@example.com ", "  secret-password  ")
	if err != nil {
		t.Fatal(err)
	}
	path := m.loginPath(p.ID)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "secret-password") {
		t.Fatal("password stored in plaintext")
	}
	info, _ := os.Stat(path)
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal("login file is not private")
	}
	meta, err := m.GetProfileLogin(p.ID)
	if err != nil || meta.Username != "user@example.com" || !meta.PasswordSaved {
		t.Fatal("saved metadata missing", meta, err)
	}
	public, _ := json.Marshal([]any{m.GetProfiles(), meta, p})
	if strings.Contains(string(public), "secret-password") {
		t.Fatal("password exposed to UI")
	}
	credentials, err := m.loginVault.read(path)
	if err != nil || credentials.password != "  secret-password  " {
		t.Fatal("password whitespace changed or decryption failed", err)
	}
	m.loginVault.key = nil // Simulate reopening with only the OS-held key available.
	credentials, err = m.loginVault.read(path)
	if err != nil || credentials.username != "user@example.com" || credentials.password != "  secret-password  " {
		t.Fatal("saved login did not survive reopening", err)
	}
	s, err := m.session(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	fromSession, err := s.loginCredentials()
	if err != nil || fromSession.revision != credentials.revision {
		t.Fatal("profile session did not receive its login", err)
	}
}

func TestProfileLoginMissingKeyDoesNotReplaceIt(t *testing.T) {
	m := loginTestProfiles(t)
	p, err := m.CreateProfileWithLogin("Business", "user@example.com", "secret")
	if err != nil {
		t.Fatal(err)
	}
	m.loginVault.key = nil
	m.loginVault.getKey = func(string, string) (string, error) { return "", keyring.ErrNotFound }
	m.loginVault.setKey = func(string, string, string) error {
		t.Fatal("reading an existing login replaced its missing encryption key")
		return nil
	}
	if _, err := m.loginVault.read(m.loginPath(p.ID)); err == nil {
		t.Fatal("missing encryption key was accepted")
	}
}

func TestProfileLoginEditKeepReplaceClearAndIsolation(t *testing.T) {
	m := loginTestProfiles(t)
	p, err := m.CreateProfileWithLogin("Business", "user@example.com", "first-secret")
	if err != nil {
		t.Fatal(err)
	}
	other, _ := m.CreateProfile("Manual login")
	if meta, _ := m.GetProfileLogin(other.ID); meta.Username != "" || meta.PasswordSaved {
		t.Fatal("new profile inherited login")
	}
	s, _ := m.session(p.ID)
	s.loginAttempt = "previous-attempt"
	if _, err = m.SaveProfileWithLogin(p.ID, "Renamed", "user@example.com", "", false); err != nil {
		t.Fatal(err)
	}
	credentials, _ := s.loginCredentials()
	if credentials.password != "first-secret" {
		t.Fatal("blank password deleted saved login")
	}
	if s.loginAttempt != "" {
		t.Fatal("edit did not permit a new automatic login attempt")
	}
	if _, err = m.SaveProfileWithLogin(p.ID, "Renamed", "changed@example.com", "", false); err == nil {
		t.Fatal("new username inherited old password")
	}
	if _, err = m.SaveProfileWithLogin(p.ID, "Renamed", "changed@example.com", "second-secret", false); err != nil {
		t.Fatal(err)
	}
	credentials, _ = s.loginCredentials()
	if credentials.password != "second-secret" || credentials.username != "changed@example.com" {
		t.Fatal("login was not replaced")
	}
	// Copying ciphertext to another account cannot reuse that account's password.
	data, _ := os.ReadFile(m.loginPath(p.ID))
	os.MkdirAll(filepath.Dir(m.loginPath(other.ID)), 0700)
	os.WriteFile(m.loginPath(other.ID), data, 0600)
	if _, err = m.loginVault.read(m.loginPath(other.ID)); err == nil {
		t.Fatal("copied login decrypted under another profile")
	}
	if _, err = m.SaveProfileWithLogin(p.ID, "Renamed", "", "", true); err != nil {
		t.Fatal(err)
	}
	if credentials, err = s.loginCredentials(); err != nil || credentials.password != "" {
		t.Fatal("removed password is still available", err)
	}
	if _, err = os.Stat(m.loginPath(p.ID)); !os.IsNotExist(err) {
		t.Fatal("removed login file still exists")
	}
}

func TestProfileLoginFailedRegistrySaveRollsBack(t *testing.T) {
	m := loginTestProfiles(t)
	p, err := m.CreateProfileWithLogin("Business", "user@example.com", "original-secret")
	if err != nil {
		t.Fatal(err)
	}
	original, _ := os.ReadFile(m.loginPath(p.ID))
	registry := filepath.Join(m.root, "profiles.json")
	os.Remove(registry)
	os.Mkdir(registry, 0700)
	if _, err = m.SaveProfileWithLogin(p.ID, "Changed", "user@example.com", "new-secret", false); err == nil {
		t.Fatal("failed registry save reported success")
	}
	after, _ := os.ReadFile(m.loginPath(p.ID))
	if string(original) != string(after) {
		t.Fatal("failed edit changed encrypted login")
	}
	if m.registry.Profiles[1].Name != "Business" {
		t.Fatal("failed edit changed profile name")
	}
	if _, err = m.CreateProfileWithLogin("New", "new@example.com", "new-secret"); err == nil {
		t.Fatal("failed create reported success")
	}
	entries, _ := os.ReadDir(filepath.Join(m.root, "profiles"))
	for _, entry := range entries {
		if entry.Name() != p.ID {
			if _, err = os.Stat(m.loginPath(entry.Name())); !os.IsNotExist(err) {
				t.Fatal("failed create left a saved password")
			}
		}
	}
}

func TestProfileLoginUnavailableKeyringManualProfilesAndDelete(t *testing.T) {
	m := loginTestProfiles(t)
	m.loginVault.getKey = func(string, string) (string, error) { return "", errors.New("private system detail") }
	p, err := m.CreateProfile("Manual login")
	if err != nil {
		t.Fatal("optional login required keyring", err)
	}
	if _, err = m.GetProfileLogin(p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = m.CreateProfileWithLogin("Auto", "user@example.com", "secret-password"); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatal("keyring error missing or leaked details", err)
	}
	m.loginVault.getKey = func(string, string) (string, error) { return base64.StdEncoding.EncodeToString(make([]byte, 32)), nil }
	if _, err = m.SaveProfileWithLogin("default", "Default profile", "default@example.com", "default-secret", false); err != nil {
		t.Fatal(err)
	}
	if err = m.DeleteProfile("default"); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(m.loginPath("default")); !os.IsNotExist(err) {
		t.Fatal("deleted default profile kept saved login")
	}
	if _, err = m.GetProfileLogin("default"); err == nil {
		t.Fatal("deleted account metadata accessible")
	}
	s, _ := m.session(p.ID)
	if _, err = s.loginCredentials(); err != nil {
		t.Fatal("manual account affected by another account deletion", err)
	}
	_, _ = s.GetLoginState(context.Background())
}

func TestProfileLoginValidationAndCorruptRemoval(t *testing.T) {
	m := loginTestProfiles(t)
	for _, pair := range [][2]string{{"user@example.com", ""}, {"", "password"}, {"u", strings.Repeat("x", 1025)}} {
		if _, err := m.CreateProfileWithLogin("Invalid", pair[0], pair[1]); err == nil {
			t.Fatal("partial or oversized login accepted")
		}
	}
	p, _ := m.CreateProfile("Manual")
	os.MkdirAll(filepath.Dir(m.loginPath(p.ID)), 0700)
	os.WriteFile(m.loginPath(p.ID), []byte("corrupt"), 0600)
	if _, err := m.GetProfileLogin(p.ID); err == nil {
		t.Fatal("corrupt login accepted")
	}
	if _, err := m.SaveProfileWithLogin(p.ID, p.Name, "", "", true); err != nil {
		t.Fatal("corrupt login could not be removed", err)
	}
}
