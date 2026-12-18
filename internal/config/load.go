package config

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// File is the path that the configuration was read from.
func (c *Config) File() string { return c.file }

// Hash is the form in which a token is stored.
func Hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// NewToken makes a caller token and the hash to put in the file.
func NewToken() (token, hash string, err error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", err
	}
	token = "gmx_" + base64.RawURLEncoding.EncodeToString(raw)
	return token, Hash(token), nil
}

// DefaultAPIHashFile is where the API hash is kept, beside the configuration,
// when the configuration names no other file.
const DefaultAPIHashFile = "api_hash"

// Load reads and checks the file. Relative paths in it are taken from the
// file's directory.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(raw, path)
}

// Parse checks the content of a file that is, or will be, at path. Relative
// paths in it are taken from path's directory. Nothing is read from disk.
func Parse(raw []byte, path string) (*Config, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var c Config
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	if err := c.check(); err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	c.file = path
	dir := filepath.Dir(path)
	if c.Files == "" {
		c.Files = filepath.Join(filepath.Dir(c.Database), "files")
	}
	if c.Engine == EngineGotd && c.APIHashFile == "" {
		c.APIHashFile = DefaultAPIHashFile
	}
	paths := []*string{&c.Database, &c.Sessions, &c.Files, &c.APIHashFile}
	for i := range c.AccountList {
		paths = append(paths, &c.AccountList[i].BotToken)
	}
	for i := range c.Webhooks {
		paths = append(paths, &c.Webhooks[i].SecretFile)
	}
	for _, a := range c.AccountList {
		if s := a.Session; s != nil {
			paths = append(paths, &s.TData, &s.PasscodeFile, &s.StringFile)
		}
	}
	for _, p := range paths {
		if *p != "" && !filepath.IsAbs(*p) {
			*p = filepath.Join(dir, *p)
		}
	}
	return &c, nil
}
