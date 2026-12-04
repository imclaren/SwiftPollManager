package main

import (
	"context"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/imclaren/keyexchange"
)

// A long-poll request reads the items while other requests add and change
// them. Run with -race.
func TestPingReadsItemsUnderLock(t *testing.T) {
	peer, err := keyexchange.New_Curve25519_SHA256_HKDF_AESGCM("")
	if err != nil {
		t.Fatal(err)
	}
	kes, err := keyexchange.New_Curve25519_SHA256_HKDF_AESGCM(peer.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore("token", kes, 0)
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
