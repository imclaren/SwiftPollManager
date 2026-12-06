// Command gobinary is an example of a Go program that a SwiftUI app runs
// with SwiftPollManager. The app writes a key and a bearer token to the
// program's standard input, and the two then exchange messages by HTTP long
// polling on 127.0.0.1. With a key, every message is encrypted with
// AES-256-GCM. The format of the messages is described in the README.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"math/rand"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/imclaren/appexit"

	"github.com/gorilla/mux"
)

type Status struct {
	ID       int64
	Error    error
	Name     string
	Status   string
	Progress float64
}

type Request struct {
	Type string
	ID   interface{}
	Data interface{}
}

type Store struct {
	sync.RWMutex

	m        map[int64]Status
	updateCh chan bool
	maxID    int64

	authToken string

	// cipher encrypts and decrypts the messages. It is nil when the app
	// gave no key, and the messages are then plain JSON.
	cipher *Cipher

	// timestampMu guards additionalDataTimestamp, the timestamp of the last
	// request accepted, because requests are handled concurrently.
	timestampMu             sync.Mutex
	additionalDataTimestamp int64

	// sentMu guards sentTimestamp, the timestamp of the last message sent.
	// The app refuses a message whose timestamp is not later than that of
	// the last one, so two messages sent in the same millisecond must still
	// carry different timestamps.
	sentMu        sync.Mutex
	sentTimestamp int64
}

// nextTimestamp returns the current time in milliseconds, or one
// millisecond after the last timestamp sent if the clock has not passed it.
func (s *Store) nextTimestamp() []byte {
	s.sentMu.Lock()
	defer s.sentMu.Unlock()
	t := CurrentTimestamp()
	if t <= s.sentTimestamp {
		t = s.sentTimestamp + 1
	}
	s.sentTimestamp = t
	return []byte(strconv.FormatInt(t, 10))
}

func main() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Flag variables. The key and the bearer token are read from the
	// standard input, because other users can read arguments with ps.
	killPID := flag.Int("pid", 0, "source process identifier (pid)") // -pid=7423
	port := flag.Int("port", 0, "port")

	flag.Parse()

	if port == nil || *port == 0 {
		fmt.Println("Exiting.  Please provide port (e.g. -port=8080))")
		os.Exit(0)
	}

	if killPID == nil || *killPID == 0 {
		fmt.Println("Exiting.  Please run script with process id to monitor (e.g. -pid=1234)")
		os.Exit(0)
	}

	// Read the key and the bearer token from the first line of the standard input.
	credentials, err := ReadCredentials(os.Stdin)
	if err != nil {
		fmt.Println("Exiting.  The standard input does not hold the credentials:", err)
		os.Exit(1)
	}

	// Exit when process with pid exits
	appexit.PID(ctx, cancel, killPID)

	// The app may send its first request in the millisecond in which the
	// binary starts, so only requests from earlier milliseconds are refused.
	s, err := NewStore(credentials, CurrentTimestamp()-1)
	if err != nil {
		fmt.Println("Exiting.", err)
		os.Exit(1)
	}

	// Randomise all items every 1.25 seconds.
	go func() {
		ticker := time.NewTicker(1250 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.randomiseAllItems()
			}
		}
	}()

	// Create the first item
	s.newItem()

	// Listen before the ready message is printed, so that the app can send
	// requests as soon as it reads that message.
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(*port)))
	if err != nil {
		panic(err)
	}
	if s.cipher != nil {
		fmt.Println("Listening on", listener.Addr(), "with encryption.")
	} else {
		fmt.Println("Listening on", listener.Addr(), "without encryption.")
	}

	httpServer := http.Server{
		Handler: s.Router(),
	}
	defer httpServer.Close()

	err = httpServer.Serve(listener)
	if err != nil && err != http.ErrServerClosed {
		panic(err)
	}
}

// NewStore makes a store that accepts requests with the bearer token of the
// credentials. With a key, the requests and the responses are encrypted.
// Requests with a timestamp at or before additionalDataTimestamp are refused.
func NewStore(credentials Credentials, additionalDataTimestamp int64) (*Store, error) {
	s := &Store{
		m:                       make(map[int64]Status),
		updateCh:                make(chan bool, 5),
		maxID:                   0,
		authToken:               credentials.Token,
		additionalDataTimestamp: additionalDataTimestamp,
	}
	if len(credentials.Key) != 0 {
		c, err := NewCipher(credentials.Key)
		if err != nil {
			return nil, err
		}
		s.cipher = c
	}
	return s, nil
}

// Router returns the HTTP handler of the store.
func (s *Store) Router() http.Handler {
	r := mux.NewRouter().StrictSlash(true)
	r.HandleFunc("/request", s.handleRequest)
	return r
}

func (s *Store) handleRequest(w http.ResponseWriter, r *http.Request) {

	// Local access only
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if ip != "127.0.0.1" {
		fmt.Println("remote access forbidden:", ip)
		w.WriteHeader(http.StatusForbidden)
		return
	}

	// Auth. The token is not printed, because it is a secret.
	if !BearerTokenMatches(r.Header.Get("Authorization"), s.authToken) {
		fmt.Println("auth failure: the bearer token does not match")
		http.Error(w, "id error", http.StatusForbidden)
		return
	}

	b, err := readBody(r)
	if err != nil {
		fmt.Println(err.Error())
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	wsRequest, err := s.decodeRequest(b)
	if err != nil {
		fmt.Println(err.Error())
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Process wsRequest
	err = s.wsHandleInput(r.Context(), wsRequest, w)
	if err != nil {
		fmt.Println(err.Error())
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
}

// decodeRequest decodes the body of a request. With encryption, it opens the
// message, and accepts it only if its timestamp is later than that of the
// last request accepted and within 50 milliseconds of the clock.
func (s *Store) decodeRequest(b []byte) (wsRequest Request, err error) {
	if s.cipher == nil {
		err = json.Unmarshal(b, &wsRequest)
		return wsRequest, err
	}

	var message Message
	err = json.Unmarshal(b, &message)
	if err != nil {
		return wsRequest, fmt.Errorf("the request is not an encrypted message: %w", err)
	}
	plaintext, err := s.cipher.Open(message)
	if err != nil {
		return wsRequest, err
	}

	// Only process new messages
	s.timestampMu.Lock()
	ts, err := AuthTimestamp(message.AdditionalData, s.additionalDataTimestamp)
	if err == nil {
		s.additionalDataTimestamp = ts
	}
	s.timestampMu.Unlock()
	if err != nil {
		return wsRequest, err
	}

	err = json.Unmarshal(plaintext, &wsRequest)
	return wsRequest, err
}

// encodeResponse encodes v as JSON and, with encryption, encrypts it with
// the current time as the additional data.
func (s *Store) encodeResponse(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if s.cipher == nil {
		return b, nil
	}
	message, err := s.cipher.Seal(b, s.nextTimestamp())
	if err != nil {
		return nil, err
	}
	return json.Marshal(message)
}

func (s *Store) wsHandleInput(ctx context.Context, wsRequest Request, w http.ResponseWriter) (err error) {

	// Handle message
	switch wsRequest.Type {

	case "ping":

		// Unmarshal inStatus
		data, ok := wsRequest.Data.(string)
		if !ok {
			return fmt.Errorf("ping data is not a string: %v", wsRequest.Data)
		}
		var inStatus []Status
		err = json.Unmarshal([]byte(data), &inStatus)
		if err != nil {
			return err
		}

		// Long poll until the local status does not match the inStatus
		m := []Status{}
		done := false
		for !done {
			done = true

			select {
			case <-ctx.Done():
				return ctx.Err()
			default:
			}

			// Read the items under the lock, because other requests change them.
			s.RLock()
			m = []Status{}
			for _, wd := range s.m {
				isClone := false
				for _, v := range inStatus {
					switch {
					case v.ID != wd.ID:
					case v.Status != wd.Status:
					default:
						isClone = true
					}
				}
				if isClone {
					continue
				}
				m = append(m, wd)
			}
			s.RUnlock()

			// Wait for status change if there is no updates to inStatus
			if len(inStatus) != 0 && len(m) == 0 {
				done = false

				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-s.updateCh:
				}
				continue
			}
		}

		// Send local status. The timestamp is taken here, after the long
		// poll, so that the app receives it within 50 milliseconds.
		b, err := s.encodeResponse(m)
		if err != nil {
			return err
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, err = w.Write(b)
		if err != nil {
			return err
		}

	case "addItem":
		s.newItem()

	case "deleteItem":
		itemString, ok := wsRequest.ID.(string)
		if !ok {
			return fmt.Errorf("request identifier is not a string: %v", wsRequest.ID)
		}
		itemID, err := strconv.ParseInt(itemString, 10, 64)
		if err != nil {
			return err
		}
		ok = s.deleteItem(itemID)
		if !ok {
			return fmt.Errorf("item to delete does not exist: %d", itemID)
		}

	default:
		return fmt.Errorf("unrecognised inbound ws message: %#v", wsRequest)
	}
	return nil

}

func (s *Store) newItem() {
	s.Lock()
	defer s.Unlock()

	s.maxID += 1
	s.m[s.maxID] = Status{
		ID:       s.maxID,
		Error:    nil,
		Name:     fmt.Sprintf("entry %d", s.maxID),
		Status:   fmt.Sprintf("%.2f %%", float64(0)*100),
		Progress: 0,
	}

	select {
	case s.updateCh <- true:
	default:
	}
}

func (s *Store) deleteItem(itemID int64) bool {
	s.Lock()
	defer s.Unlock()

	_, ok := s.m[itemID]
	if !ok {
		return false
	}
	delete(s.m, itemID)

	select {
	case s.updateCh <- true:
	default:
	}

	return true
}

func (s *Store) randomiseAllItems() {
	s.Lock()
	defer s.Unlock()

	for _, sg := range s.m {
		newProgress := rand.Float64()
		sg.Progress = newProgress
		sg.Status = fmt.Sprintf("%.2f %%", newProgress*100)
		s.m[sg.ID] = sg
	}

	select {
	case s.updateCh <- true:
	default:
	}
}
