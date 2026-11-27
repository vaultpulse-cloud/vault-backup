package secure

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestEncryptedStringRejectsWrongKey(t *testing.T) {
	key := func(b byte) string { return base64.StdEncoding.EncodeToString([]byte(strings.Repeat(string(b), 32))) }
	if err := Init(key('a')); err != nil {
		t.Fatal(err)
	}
	value, err := EncryptedString("credential").Value()
	if err != nil {
		t.Fatal(err)
	}
	if err := Init(key('b')); err != nil {
		t.Fatal(err)
	}
	var decoded EncryptedString
	if err := decoded.Scan(value); err == nil {
		t.Fatal("ciphertext encrypted with a different key must not be treated as plaintext")
	}
}
