package main

import (
	"bufio"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// KeySize is the size in bytes of the AES-256 key that the app writes to the
// standard input.
const KeySize = 32

// maxCredentialsLine is the largest line of credentials that ReadCredentials
// accepts.
const maxCredentialsLine = 4096

// maxBodySize is the largest request body that the binary reads.
const maxBodySize = 16 << 20

// Credentials are the secrets that the app writes to the binary's standard
// input as one line of JSON. Key is base64 in the JSON. When Key is empty,
// the messages are not encrypted.
type Credentials struct {
	Key   []byte `json:"key,omitempty"`
	Token string `json:"token"`
}

// ReadCredentials reads the first line of r, which must be a JSON object
// with a bearer token and, for encryption, a 32-byte key. The end of the
// input may take the place of the newline.
func ReadCredentials(r io.Reader) (c Credentials, err error) {
	line, err := bufio.NewReaderSize(io.LimitReader(r, maxCredentialsLine), maxCredentialsLine).ReadBytes('\n')
	if err != nil && !(errors.Is(err, io.EOF) && len(line) > 0) {
		return c, fmt.Errorf("the credentials line cannot be read: %w", err)
	}
	err = json.Unmarshal(line, &c)
	if err != nil {
		return c, fmt.Errorf("the credentials line is not valid JSON: %w", err)
	}
	if c.Token == "" {
		return c, errors.New("the credentials line has no token")
	}
	if len(c.Key) != 0 && len(c.Key) != KeySize {
		return c, fmt.Errorf("the key is %d bytes long, not %d", len(c.Key), KeySize)
	}
	return c, nil
}

// BearerTokenMatches reports whether the Authorization header holds the
// bearer token. The comparison takes the same time whatever the header holds.
func BearerTokenMatches(authorization, token string) bool {
	given, ok := strings.CutPrefix(authorization, "Bearer ")
	if !ok {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(given), []byte(token)) == 1
}

// Message is an encrypted message as JSON. Each field is base64 in the JSON.
// Ciphertext is the ciphertext followed by the 16-byte tag, as Go's
// cipher.AEAD gives it. AdditionalData is authenticated but not encrypted.
type Message struct {
	Nonce          []byte `json:"nonce"`
	Ciphertext     []byte `json:"ciphertext"`
	AdditionalData []byte `json:"additionalData"`
}

// Cipher encrypts and decrypts messages with AES-256-GCM.
type Cipher struct {
	aead cipher.AEAD
}

// NewCipher returns a Cipher for a 32-byte key.
func NewCipher(key []byte) (*Cipher, error) {
	if len(key) != KeySize {
		return nil, fmt.Errorf("the key is %d bytes long, not %d", len(key), KeySize)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Cipher{aead: aead}, nil
}

// Seal encrypts plaintext with a random 12-byte nonce, and authenticates
// additionalData with it.
func (c *Cipher) Seal(plaintext, additionalData []byte) (Message, error) {
	nonce := make([]byte, c.aead.NonceSize())
	_, err := rand.Read(nonce)
	if err != nil {
		return Message{}, err
	}
	return c.sealWithNonce(nonce, plaintext, additionalData), nil
}

// sealWithNonce encrypts plaintext with the nonce given. It is separate from
// Seal so that the tests can check a fixed example. A nonce must never be
// used twice with the same key.
func (c *Cipher) sealWithNonce(nonce, plaintext, additionalData []byte) Message {
	return Message{
		Nonce:          nonce,
		Ciphertext:     c.aead.Seal(nil, nonce, plaintext, additionalData),
		AdditionalData: additionalData,
	}
}

// Open decrypts a message, and returns an error if the message, its nonce or
// its additional data has been changed, or if it was encrypted with another key.
func (c *Cipher) Open(m Message) ([]byte, error) {
	if len(m.Nonce) != c.aead.NonceSize() {
		return nil, fmt.Errorf("the nonce is %d bytes long, not %d", len(m.Nonce), c.aead.NonceSize())
	}
	plaintext, err := c.aead.Open(nil, m.Nonce, m.Ciphertext, m.AdditionalData)
	if err != nil {
		return nil, errors.New("the message cannot be decrypted")
	}
	return plaintext, nil
}

// CurrentTimestamp is the current time since 1970 in milliseconds.
func CurrentTimestamp() int64 {
	return time.Now().UnixMilli()
}

// CurrentTimestampBytes is the current time since 1970 in milliseconds, as
// decimal text.
func CurrentTimestampBytes() []byte {
	return []byte(strconv.FormatInt(CurrentTimestamp(), 10))
}

// AuthTimestamp parses additionalData as a timestamp in milliseconds since
// 1970, and accepts it only if it is later than latestTimestamp and within 50
// milliseconds of the clock.
func AuthTimestamp(additionalData []byte, latestTimestamp int64) (ts int64, err error) {
	ts, err = strconv.ParseInt(string(additionalData), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("timestamp invalid format: %w", err)
	}
	if ts <= latestTimestamp {
		return 0, errors.New("timestamp expired")
	}

	// Allow up to 50 milliseconds of jitter.  A negative delta means that the timestamp is ahead of the local clock.
	delta := CurrentTimestamp() - ts
	switch {
	case delta < -50:
		return 0, errors.New("timestamp in the future error")
	case delta > 50:
		return 0, errors.New("timestamp in the past error")
	}
	return ts, nil
}

// readBody reads the body of a request, up to maxBodySize bytes.
func readBody(r *http.Request) ([]byte, error) {
	return io.ReadAll(http.MaxBytesReader(nil, r.Body, maxBodySize))
}
