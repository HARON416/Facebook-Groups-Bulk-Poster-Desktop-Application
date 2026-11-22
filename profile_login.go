package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/zalando/go-keyring"
)

type ProfileLogin struct {
	Username      string `json:"username"`
	PasswordSaved bool   `json:"passwordSaved"`
}

type facebookCredentials struct{ username, password, revision string }
type encryptedLogin struct {
	Username   string `json:"username"`
	Nonce      []byte `json:"nonce"`
	Ciphertext []byte `json:"ciphertext"`
}
type profileLoginVault struct {
	mu     sync.Mutex
	root   string
	key    []byte
	getKey func(string, string) (string, error)
	setKey func(string, string, string) error
}

const loginReadError = "Could not read saved Facebook login."
const loginSaveError = "Could not save Facebook login."
const loginPairError = "Enter both username and password, or leave both blank."
const loginKeyringError = "Could not access secure credential storage. Unlock your system keyring and try again."

func (m *ProfileService) loginVaultLocked() *profileLoginVault {
	if m.loginVault == nil {
		m.loginVault = &profileLoginVault{root: m.root, getKey: keyring.Get, setKey: keyring.Set}
	}
	return m.loginVault
}
func (m *ProfileService) loginPath(id string) string {
	if id == "default" {
		return filepath.Join(m.root, "facebook-login.json")
	}
	return filepath.Join(m.root, "profiles", id, "facebook-login.json")
}

func (v *profileLoginVault) encryptionKeyLocked(create bool) ([]byte, error) {
	if len(v.key) == 32 {
		return v.key, nil
	}
	root, err := filepath.Abs(v.root)
	if err != nil {
		return nil, errors.New(loginKeyringError)
	}
	digest := sha256.Sum256([]byte(filepath.Clean(root)))
	account := hex.EncodeToString(digest[:])
	value, err := v.getKey("app.postika.facebook-login", account)
	if errors.Is(err, keyring.ErrNotFound) {
		if !create {
			return nil, errors.New(loginKeyringError)
		}
		key := make([]byte, 32)
		if _, err = rand.Read(key); err != nil {
			return nil, errors.New(loginKeyringError)
		}
		if err = v.setKey("app.postika.facebook-login", account, base64.StdEncoding.EncodeToString(key)); err != nil {
			return nil, errors.New(loginKeyringError)
		}
		v.key = key
		return key, nil
	}
	if err != nil {
		return nil, errors.New(loginKeyringError)
	}
	key, err := base64.StdEncoding.DecodeString(value)
	if err != nil || len(key) != 32 {
		return nil, errors.New(loginKeyringError)
	}
	v.key = key
	return key, nil
}

func readEncryptedLogin(path string) (encryptedLogin, []byte, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return encryptedLogin{}, nil, nil
	}
	if err != nil {
		return encryptedLogin{}, nil, errors.New(loginReadError)
	}
	var stored encryptedLogin
	if json.Unmarshal(data, &stored) != nil || stored.Username == "" || len(stored.Ciphertext) == 0 || len(stored.Nonce) != 12 {
		return encryptedLogin{}, nil, errors.New(loginReadError)
	}
	return stored, data, nil
}
func (v *profileLoginVault) info(path string) (ProfileLogin, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	stored, _, err := readEncryptedLogin(path)
	return ProfileLogin{Username: stored.Username, PasswordSaved: len(stored.Ciphertext) > 0}, err
}
func loginAAD(path, username string) []byte {
	absolute, _ := filepath.Abs(path)
	return []byte("postika-facebook-login:" + filepath.Clean(absolute) + "\x00" + username)
}
func (v *profileLoginVault) read(path string) (facebookCredentials, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	stored, _, err := readEncryptedLogin(path)
	if err != nil {
		return facebookCredentials{}, err
	}
	if stored.Username == "" {
		return facebookCredentials{}, nil
	}
	key, err := v.encryptionKeyLocked(false)
	if err != nil {
		return facebookCredentials{}, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return facebookCredentials{}, errors.New(loginReadError)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return facebookCredentials{}, errors.New(loginReadError)
	}
	password, err := gcm.Open(nil, stored.Nonce, stored.Ciphertext, loginAAD(path, stored.Username))
	if err != nil {
		return facebookCredentials{}, errors.New(loginReadError)
	}
	return facebookCredentials{username: stored.Username, password: string(password), revision: base64.StdEncoding.EncodeToString(stored.Nonce)}, nil
}
func writeLoginFile(path string, data []byte) error {
	if data == nil {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return errors.New(loginSaveError)
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return errors.New(loginSaveError)
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".facebook-login-*")
	if err != nil {
		return errors.New(loginSaveError)
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(data)
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		return errors.New(loginSaveError)
	}
	return nil
}

// The rollback contains encrypted bytes only. Profile rename/create and login
// changes either save together or restore the previous login file.
func (v *profileLoginVault) update(path, username, password string, clear bool) (func() error, error) {
	noop := func() error { return nil }
	username = strings.TrimSpace(username)
	if !clear && username == "" && password == "" {
		return noop, nil
	}
	if len(username) > 320 || len(password) > 1024 {
		return nil, errors.New(loginPairError)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if clear {
		old, err := os.ReadFile(path)
		if err != nil && !os.IsNotExist(err) {
			return nil, errors.New(loginSaveError)
		}
		if err = writeLoginFile(path, nil); err != nil {
			return nil, err
		}
		return func() error { v.mu.Lock(); defer v.mu.Unlock(); return writeLoginFile(path, old) }, nil
	}
	stored, old, err := readEncryptedLogin(path)
	if err != nil {
		return nil, err
	}
	var data []byte
	if !clear {
		if username == "" {
			return nil, errors.New(loginPairError)
		}
		if password == "" {
			if username == stored.Username && len(stored.Ciphertext) > 0 {
				return noop, nil
			}
			return nil, errors.New(loginPairError)
		}
		key, err := v.encryptionKeyLocked(true)
		if err != nil {
			return nil, err
		}
		block, err := aes.NewCipher(key)
		if err != nil {
			return nil, errors.New(loginSaveError)
		}
		gcm, err := cipher.NewGCM(block)
		if err != nil {
			return nil, errors.New(loginSaveError)
		}
		nonce := make([]byte, gcm.NonceSize())
		if _, err = rand.Read(nonce); err != nil {
			return nil, errors.New(loginSaveError)
		}
		data, err = json.Marshal(encryptedLogin{Username: username, Nonce: nonce, Ciphertext: gcm.Seal(nil, nonce, []byte(password), loginAAD(path, username))})
		if err != nil {
			return nil, errors.New(loginSaveError)
		}
	}
	if err = writeLoginFile(path, data); err != nil {
		return nil, err
	}
	return func() error { v.mu.Lock(); defer v.mu.Unlock(); return writeLoginFile(path, old) }, nil
}

func (m *ProfileService) GetProfileLogin(id string) (ProfileLogin, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return ProfileLogin{}, errors.New("Postika is shutting down")
	}
	for _, profile := range m.registry.Profiles {
		if profile.ID == id {
			return m.loginVaultLocked().info(m.loginPath(id))
		}
	}
	return ProfileLogin{}, errors.New("Account profile was not found")
}
