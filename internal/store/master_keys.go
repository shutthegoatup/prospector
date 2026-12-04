package store

import (
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// KeySize is the length of a master key and of each key derived from it.
const KeySize = 32

// ParseKeys reads PROSPECTOR_SECRET_KEYS, comma-separated "<version>:<64 hex>" entries,
// and derives a key from each for every one of purposes. Empty means no keys, and a nil
// keyring.
func ParseKeys(spec string, purposes []Purpose) (*Keyring, error) {
	if strings.TrimSpace(spec) == "" {
		return nil, nil
	}
	k := &Keyring{ByKID: map[string]SecretKey{}}
	for entry := range strings.SplitSeq(spec, ",") {
		version, material, ok := strings.Cut(strings.TrimSpace(entry), ":")
		if !ok {
			return nil, errors.New(`PROSPECTOR_SECRET_KEYS: an entry looks like "<version>:<64 hex characters>"`)
		}
		v, err := strconv.Atoi(version)
		if err != nil || v < 0 || strconv.Itoa(v) != version {
			// The entry isn't quoted: written the wrong way round, its version is the key.
			return nil, errors.New(`PROSPECTOR_SECRET_KEYS: a version is a plain whole number, as in "1:<64 hex characters>"`)
		}
		if _, twice := k.ByKID[version]; twice {
			return nil, fmt.Errorf("PROSPECTOR_SECRET_KEYS: version %d is given twice", v)
		}
		// Not wrapped: the error would quote the key.
		master, err := hex.DecodeString(material)
		if err != nil || len(master) != KeySize {
			return nil, fmt.Errorf("PROSPECTOR_SECRET_KEYS: version %d must be %d hex characters", v, 2*KeySize)
		}
		key := SecretKey{Kid: version, Derived: map[Purpose][]byte{}}
		for _, p := range purposes {
			if key.Derived[p], err = hkdf.Key(sha256.New, master, nil, string(p), KeySize); err != nil {
				return nil, err
			}
		}
		k.Versions = append(k.Versions, key)
		k.ByKID[version] = key
	}
	return k, nil
}
