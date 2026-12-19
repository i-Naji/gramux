package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/i-Naji/gramux/internal/config"
)

// apiCreds are the Telegram API ID and hash that the gotd engine signs in with.
type apiCreds struct {
	ID       int
	Hash     string
	IDFrom   string // where the ID came from: the environment or the configuration
	HashFrom string // where the hash came from: the environment or a file
}

const apiAppsURL = "https://my.telegram.org/apps"

// errNoAPI says how to give Gramux its API ID and hash.
var errNoAPI = errors.New("Gramux has no Telegram API ID and hash. Run gramux setup to save them once (you get them at " + apiAppsURL + "), or set TELEGRAM_API_ID and TELEGRAM_API_HASH")

// apiCredentials finds the API ID and hash: the environment first, then the
// configuration's api_id and its private hash file. A part that is found
// nowhere is left empty; an unusable one is an error.
func apiCredentials(cfg *config.Config, getenv func(string) string) (apiCreds, error) {
	var a apiCreds
	if v := strings.TrimSpace(getenv("TELEGRAM_API_ID")); v != "" {
		id, err := strconv.Atoi(v)
		if err != nil || id <= 0 {
			return a, errors.New("TELEGRAM_API_ID must be the number from " + apiAppsURL)
		}
		a.ID, a.IDFrom = id, "TELEGRAM_API_ID"
	} else if cfg.APIID > 0 {
		a.ID, a.IDFrom = cfg.APIID, "api_id in "+cfg.File()
	}
	if v := strings.TrimSpace(getenv("TELEGRAM_API_HASH")); v != "" {
		a.Hash, a.HashFrom = v, "TELEGRAM_API_HASH"
		return a, nil
	}
	path, named := getenv("TELEGRAM_API_HASH_FILE"), true
	if path == "" {
		path, named = cfg.APIHashFile, false
	}
	if path == "" {
		return a, nil
	}
	hash, err := readAPIHash(path)
	if errors.Is(err, fs.ErrNotExist) && !named {
		return a, nil
	}
	if err != nil {
		return a, err
	}
	a.Hash, a.HashFrom = hash, path
	return a, nil
}

// complete reports whether both parts were found.
func (a apiCreds) complete() bool { return a.ID > 0 && a.Hash != "" }

// readAPIHash reads a hash file, which only its owner may read.
func readAPIHash(path string) (string, error) {
	if _, err := os.Stat(path); err != nil {
		return "", err
	}
	if checkPrivateFile(path) != fileFine {
		return "", fmt.Errorf("the API hash file %s must be a regular file that only you can read (chmod 600 %s)", path, path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	hash := strings.TrimSpace(string(raw))
	if err := checkAPIHash(hash); err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	return hash, nil
}

var apiHashForm = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)

// checkAPIID accepts the api_id of my.telegram.org: a positive number.
func checkAPIID(v string) error {
	if id, err := strconv.Atoi(strings.TrimSpace(v)); err != nil || id <= 0 {
		return errors.New("api_id is a number, such as 1234567")
	}
	return nil
}

// checkAPIHash accepts the api_hash of my.telegram.org: 32 hex digits. A bot
// token, which people paste here by mistake, has a colon.
func checkAPIHash(v string) error {
	v = strings.TrimSpace(v)
	if strings.Contains(v, ":") {
		return errors.New("that looks like a bot token; api_hash is the 32 letters and digits on " + apiAppsURL)
	}
	if !apiHashForm.MatchString(v) {
		return errors.New("api_hash is 32 letters and digits (0-9, a-f)")
	}
	return nil
}
