package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// The fixed example is also checked by the Swift tests, in
// Tests/SwiftPollManagerTests/CryptoTests.swift, so that both sides are known
// to produce and accept the same messages.
const (
	exampleKey            = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="
	exampleNonce          = "AAECAwQFBgcICQoL"
	exampleAdditionalData = "1700000000000"
	examplePlaintext      = `{"Type":"ping","ID":"","Data":"[]"}`
	exampleCiphertext     = "PCCCYrWA4CGvMf7l1stUT8qSpQ7SWXNefAaR5D9TIulcMtNdrZjKcZ1mLmeuzeljIWm1"
)

func newKey(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, KeySize)
	for i := range key {
		key[i] = byte(i * 7)
	}
	return key
}

func newTestStore(t *testing.T, key []byte) *Store {
	t.Helper()
	s, err := NewStore(Credentials{Key: key, Token: "token"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A long-poll request reads the items while other requests add and change
// them. Run with -race.
func TestPingReadsItemsUnderLock(t *testing.T) {
	s := newTestStore(t, newKey(t))
	s.newItem()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			s.newItem()
			s.randomiseAllItems()
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			err := s.wsHandleInput(context.Background(), Request{Type: "ping", Data: "[]"}, httptest.NewRecorder())
			if err != nil {
				t.Error(err)
				return
			}
		}
	}()
	wg.Wait()
}

func TestReadCredentials(t *testing.T) {
	key := newKey(t)
	line, err := json.Marshal(Credentials{Key: key, Token: "abc"})
	if err != nil {
		t.Fatal(err)
	}

	// A line with a key, followed by other input that is not read as part of it.
	c, err := ReadCredentials(bytes.NewReader(append(line, []byte("\nmore")...)))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(c.Key, key) || c.Token != "abc" {
		t.Fatalf("got %+v", c)
	}

	// The end of the input takes the place of the newline.
	_, err = ReadCredentials(bytes.NewReader(line))
	if err != nil {
		t.Fatal(err)
	}

	// Without a key, the messages are not encrypted.
	c, err = ReadCredentials(strings.NewReader(`{"token":"abc"}` + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Key) != 0 {
		t.Fatalf("got a key of %d bytes", len(c.Key))
	}

	for _, bad := range []string{
		"",
		"\n",
		"not json\n",
		`{"key":"` + base64.StdEncoding.EncodeToString(key) + `"}` + "\n",
		`{"key":"AAEC","token":"abc"}` + "\n",
		`{"key":"not base64","token":"abc"}` + "\n",
	} {
		_, err := ReadCredentials(strings.NewReader(bad))
		if err == nil {
			t.Errorf("ReadCredentials(%q) gave no error", bad)
		}
	}
}

// The fixed example gives the same ciphertext as CryptoKit in the Swift tests.
func TestFixedExample(t *testing.T) {
	key, _ := base64.StdEncoding.DecodeString(exampleKey)
	nonce, _ := base64.StdEncoding.DecodeString(exampleNonce)
	c, err := NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	m := c.sealWithNonce(nonce, []byte(examplePlaintext), []byte(exampleAdditionalData))
	if got := base64.StdEncoding.EncodeToString(m.Ciphertext); got != exampleCiphertext {
		t.Fatalf("ciphertext %s, want %s", got, exampleCiphertext)
	}

	// The JSON of the message has base64 fields with the documented names.
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"nonce":"` + exampleNonce + `","ciphertext":"` + exampleCiphertext + `","additionalData":"` +
		base64.StdEncoding.EncodeToString([]byte(exampleAdditionalData)) + `"}`
	if string(b) != want {
		t.Fatalf("JSON %s, want %s", b, want)
	}

	plaintext, err := c.Open(m)
	if err != nil {
		t.Fatal(err)
	}
	if string(plaintext) != examplePlaintext {
		t.Fatalf("plaintext %q", plaintext)
	}
}

func TestCipherRefusesChangedMessages(t *testing.T) {
	c, err := NewCipher(newKey(t))
	if err != nil {
		t.Fatal(err)
	}
	m, err := c.Seal([]byte("hello"), []byte("123"))
	if err != nil {
		t.Fatal(err)
	}
	m2, err := c.Seal([]byte("hello"), []byte("123"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(m.Nonce, m2.Nonce) || len(m.Nonce) != 12 {
		t.Fatalf("nonces %x and %x are not random 12-byte nonces", m.Nonce, m2.Nonce)
	}

	changed := []func(Message) Message{
		func(m Message) Message { m.Ciphertext = flip(m.Ciphertext, 0); return m },
		func(m Message) Message { m.Ciphertext = flip(m.Ciphertext, len(m.Ciphertext)-1); return m },
		func(m Message) Message { m.Nonce = flip(m.Nonce, 0); return m },
		func(m Message) Message { m.AdditionalData = []byte("124"); return m },
		func(m Message) Message { m.Nonce = m.Nonce[:8]; return m },
	}
	for i, change := range changed {
		_, err := c.Open(change(m))
		if err == nil {
			t.Errorf("change %d was accepted", i)
		}
	}

	other := newKey(t)
	other[0] ^= 1
	oc, err := NewCipher(other)
	if err != nil {
		t.Fatal(err)
	}
	_, err = oc.Open(m)
	if err == nil {
		t.Error("a message was opened with another key")
	}

	_, err = NewCipher(other[:16])
	if err == nil {
		t.Error("NewCipher accepted a 16-byte key")
	}
}

func flip(b []byte, i int) []byte {
	b = bytes.Clone(b)
	b[i] ^= 1
	return b
}

func TestAuthTimestamp(t *testing.T) {
	now := CurrentTimestamp()
	ts := func(offset int64) []byte { return []byte(strconv.FormatInt(now+offset, 10)) }

	_, err := AuthTimestamp(ts(0), 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		ad     []byte
		latest int64
		want   string
	}{
		{ts(10_000), 0, "timestamp in the future error"},
		{ts(-10_000), 0, "timestamp in the past error"},
		{ts(0), now, "timestamp expired"},
		{[]byte("abc"), 0, "timestamp invalid format"},
	} {
		_, err := AuthTimestamp(c.ad, c.latest)
		if err == nil || !strings.HasPrefix(err.Error(), c.want) {
			t.Errorf("AuthTimestamp(%s, %d) gave %v, want %q", c.ad, c.latest, err, c.want)
		}
	}
}

func TestBearerTokenMatches(t *testing.T) {
	if !BearerTokenMatches("Bearer abc", "abc") {
		t.Error("the token was refused")
	}
	for _, h := range []string{"", "abc", "Bearer abd", "Bearer ab", "bearer abc"} {
		if BearerTokenMatches(h, "abc") {
			t.Errorf("%q was accepted", h)
		}
	}
}

// post sends a body to the test server with a bearer token, and returns the
// status and the body of the response.
func post(t *testing.T, url, token string, body []byte) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url+"/request", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, b
}

// The app's side is played by the test. It encrypts a request, which the
// binary's handler decrypts, and decrypts the encrypted response.
func TestEncryptedRequestAndResponse(t *testing.T) {
	key := newKey(t)
	s := newTestStore(t, key)
	s.additionalDataTimestamp = CurrentTimestamp() - 1000
	s.newItem()
	server := httptest.NewServer(s.Router())
	defer server.Close()

	app, err := NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	encrypt := func(r Request) []byte {
		plaintext, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		m, err := app.Seal(plaintext, CurrentTimestampBytes())
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	status, _ := post(t, server.URL, "token", encrypt(Request{Type: "addItem"}))
	if status != http.StatusOK {
		t.Fatalf("addItem status %d", status)
	}

	ping := encrypt(Request{Type: "ping", ID: "", Data: "[]"})
	status, body := post(t, server.URL, "token", ping)
	if status != http.StatusOK {
		t.Fatalf("ping status %d: %s", status, body)
	}
	var m Message
	err = json.Unmarshal(body, &m)
	if err != nil {
		t.Fatalf("the response is not an encrypted message: %v: %s", err, body)
	}
	plaintext, err := app.Open(m)
	if err != nil {
		t.Fatal(err)
	}
	_, err = AuthTimestamp(m.AdditionalData, 0)
	if err != nil {
		t.Fatal(err)
	}
	var items []Status
	err = json.Unmarshal(plaintext, &items)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("got %d items, want 2", len(items))
	}

	// The same request a second time is refused, because its timestamp is not new.
	status, _ = post(t, server.URL, "token", ping)
	if status != http.StatusBadRequest {
		t.Errorf("a replayed request gave status %d", status)
	}

	// A request with another token is refused.
	status, _ = post(t, server.URL, "other", encrypt(Request{Type: "addItem"}))
	if status != http.StatusForbidden {
		t.Errorf("a request with another token gave status %d", status)
	}

	// A request that is not encrypted is refused.
	plain, _ := json.Marshal(Request{Type: "addItem"})
	status, _ = post(t, server.URL, "token", plain)
	if status != http.StatusBadRequest {
		t.Errorf("a plain request gave status %d", status)
	}
}

// Without a key, the requests and the responses are plain JSON.
func TestWithoutEncryption(t *testing.T) {
	s := newTestStore(t, nil)
	s.newItem()
	server := httptest.NewServer(s.Router())
	defer server.Close()

	body, _ := json.Marshal(Request{Type: "ping", ID: "", Data: "[]"})
	status, resp := post(t, server.URL, "token", body)
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, resp)
	}
	var items []Status
	err := json.Unmarshal(resp, &items)
	if err != nil {
		t.Fatalf("%v: %s", err, resp)
	}
	if len(items) != 1 {
		t.Fatalf("got %d items, want 1", len(items))
	}
}
