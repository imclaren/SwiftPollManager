# SwiftPollManager

SwiftPollManager is a Swift package that runs a Go program inside a native
macOS SwiftUI app, as an alternative to an Electron app or a GUI toolkit.
The app starts the Go program as a bundled binary, and the two communicate
by [HTTP long polling](https://en.wikipedia.org/wiki/Push_technology#Long_polling)
on the local machine. The messages are encrypted with AES-256-GCM, with
CryptoKit in the app and the Go standard library in the Go program. The
binary is run with
[imclaren/SwiftProcessManager](https://github.com/imclaren/SwiftProcessManager).
An example Go program is in `gobinary`.

> **Designed for macOS 12, for older Intel Macs that cannot be upgraded
> past it.** Apple ended macOS updates for many Intel Macs at macOS 12. The
> package and its example binaries run there. The binaries are built with
> Go 1.26, the last Go that runs on macOS 12, for Intel and for Apple
> silicon. The messages are protected with post-quantum strength without
> any algorithm that macOS 12 lacks. The app passes a random 256-bit key
> to the binary over its standard input, so there is no public-key
> exchange, which a quantum computer could break, and AES-256-GCM keeps
> about 128 bits of security against one.
>
> **For new apps, use [vero](https://github.com/imclaren/vero) instead.**
> vero's native front end talks to its Go worker over a pipe, so the
> messages never leave the two processes and need no encryption. This
> package is maintained as an example of post-quantum encryption between a
> SwiftUI app and a Go program on macOS 12.

## Purpose

The interface of an app can be written in SwiftUI while its work is done in
Go. The app then needs to start the Go program, share a key with it, and
receive its updates as they happen. `PollManager` does this as follows.

- The app makes a random 256-bit key with CryptoKit's `SymmetricKey` and a
  bearer token of 32 random bytes. It passes its process identifier and a
  port to the binary as arguments, in the form `-key=value`.
- Each time the binary starts, the app writes the key and the token to the
  binary's standard input as one line of JSON, and then closes the
  standard input. The key and the token are never passed as arguments,
  because other users of the Mac can read arguments with `ps`.
- The binary reads the line, listens for HTTP requests on 127.0.0.1 at the
  port, and prints a line that starts with `Listening on`.
- The app sends each request as an HTTP POST to `http://127.0.0.1:PORT`,
  encrypted, with the token as the bearer token.
- To receive updates, the app sends a request that the binary holds open
  until it has something new, and then answers. The app sends the next such
  request as soon as the answer arrives, so updates reach it as they
  happen.
- Each message in either direction is encrypted with AES-256-GCM and a new
  random 12-byte nonce. It carries the time of sending as its additional
  data, and each side refuses a message that is late or older than the
  last one that it accepted.
- The binary exits when the app's process exits. If the binary exits
  first, the app starts it again and gives it the same key and token.

No key exchange is needed, because the app starts the binary itself and
can give it the key over a pipe that only the two processes share. HTTPS
between an app and a program on the same Mac needs a certificate that the
app trusts, which is complex to arrange. HTTP is simple, so the package
encrypts the messages themselves instead.

[imclaren/SwiftStreamManager](https://github.com/imclaren/SwiftStreamManager)
does the same over WebSockets. On a laptop that is often put to sleep and
woken, its WebSocket connection can fail after a long time. This package
was written to avoid that problem.

## When to use it and when not to

Use it when all of the following are true:

- the app runs on macOS 12 or later and can bundle a Go binary;
- the binary needs to send updates to the app as they happen;
- the Mac may be put to sleep and woken often;
- the app must run on a Mac that cannot update beyond macOS 12, so vero is
  not an option.

Do not use it in these cases:

- **A new app.** Use [vero](https://github.com/imclaren/vero), whose front
  end and worker exchange messages over a pipe, with no network and no
  encryption.
- **iOS.** The package declares iOS 13, but it does not build for iOS,
  because `PollManager` uses `ProcessManager`, which exists only on macOS.
- **macOS 11 or earlier.** The package declares macOS 12, and the example
  binary is built for macOS 12.
- **A server on another machine.** The example binary listens only on
  127.0.0.1, and the key reaches it through its standard input, which only
  the process that starts it can write.
- **Messages that must all arrive.** A response that is late by more than
  50 milliseconds is refused.

## Installation

Create a new macOS app project in Xcode, then do the following:

- choose File, then Add Package Dependencies, and enter
  `https://github.com/imclaren/SwiftPollManager`;
- in the target's Signing & Capabilities, under App Sandbox, select
  Network: Incoming Connections (Server);
- in the same place, select Network: Outgoing Connections (Client).

In `Package.swift`, the dependency is the following.

```swift
.package(url: "https://github.com/imclaren/SwiftPollManager", branch: "main")
```

The package declares macOS 12 or later. It depends on the `main` branch of
SwiftProcessManager and on CryptoKit, which is part of macOS.

Build the example Go binary for both Mac architectures with the following
commands. Go 1.26 is the last version of Go that supports macOS 12, so the
commands use the Go 1.26.11 toolchain, which the `go` command downloads if
it is not installed. The example binary uses cgo on arm64, so
`MACOSX_DEPLOYMENT_TARGET` sets the version of macOS for which the C code
is compiled, and `-a` rebuilds the packages that Go's build cache holds for
another version.

    git clone https://github.com/imclaren/SwiftPollManager
    cd SwiftPollManager/gobinary
    export GOTOOLCHAIN=go1.26.11 MACOSX_DEPLOYMENT_TARGET=12.0
    GOOS=darwin GOARCH=amd64 go build -a -o gobinary-darwin-amd64 && GOOS=darwin GOARCH=arm64 go build -a -o gobinary-darwin-arm64

Check that both binaries declare macOS 12.0 with the following command.
For each binary, it prints `minos 12.0`.

    for f in gobinary-darwin-amd64 gobinary-darwin-arm64; do otool -l $f | grep minos; done

The repository also holds copies of both binaries, built on 6 December
2026 with Go 1.26.11 from the current `gobinary.go`, which the commands
above replace. Drag `gobinary-darwin-amd64` and `gobinary-darwin-arm64`
into the Xcode project, so that they are copied into the app bundle.

## Usage

Replace `ContentView.swift` in the new project with the following code.
The app shows a list of items whose progress the binary changes every 1.25
seconds, with a button that adds an item and a button on each item that
deletes it.

```swift
import SwiftUI
import SwiftPollManager

public struct Item: Codable, Identifiable {
    public var id: Int64

    let error: String?
    let name: String
    let status: String
    let progress: Double

    enum CodingKeys: String, CodingKey {
        case id = "ID"
        case error = "Error"
        case name = "Name"
        case status = "Status"
        case progress = "Progress"
    }
}

struct ContentView: View {
    @ObservedObject var ip: ItemsProvider = ItemsProvider()

    var body: some View {
        List {
            HStack {
                Button(action: {
                    ip.publish(type: "addItem", id: "", data: "")
                }, label: {
                    Image(systemName: "plus")
                })
                .disabled(ip.isWaiting)

                Spacer()
            }
            ForEach(ip.items) { item in
                HStack {
                    Text("\(item.name) (\(item.status))")
                    ProgressView(value: item.progress)
                    Spacer()
                    Button(action: {
                        ip.publish(type: "deleteItem", id: String(item.id), data: "")
                        ip.items = ip.items.filter { $0.id != item.id }
                    }, label: {
                        Image(systemName: "trash")
                    })
                    .disabled(ip.isWaiting)
                }
            }
        }
    }
}

class ItemsProvider: ObservableObject {
    @ObservedObject var pm: PollManager = PollManager()
    @Published var items: [Item] = [Item]()

    private var isFirstRun: Bool = true
    private var port = 0

    // True while a request waits for its response.
    @Published var isWaiting = false

    init() {
        let binName = self.pm.systemArchitecture() == "arm64" ? "gobinary-darwin-arm64" : "gobinary-darwin-amd64"
        port = self.pm.randomOpenPort(8001..<9000)

        // Add the binary's arguments. The key and the bearer token are written to its standard input instead.
        self.pm.processManager.addPIDAsArgument("pid")
        self.pm.processManager.addArgument("port", value: port)

        Task(priority: .medium) {

            // Run the Go binary.
            await self.pm.subscribeWithBinary(
                binURL: Bundle.main.url(forResource: binName, withExtension: nil)!,
                withRetry: true,
                pingTimeout: {
                    print("ping timeout")
                },
                standardOutput: { output in
                    print(output)

                    // Start long polling when the binary first says that it listens.
                    if self.isFirstRun && output.contains("Listening on") {
                        self.isFirstRun = false
                        Task {
                            while true {
                                try? await Task.sleep(nanoseconds: 100_000_000)
                                if let items = try? self.pm.objectAsString(self.items) {
                                    self.publish(type: "ping", id: "", data: items)
                                }
                            }
                        }
                    }
                },
                taskExitNotification: { err in
                    print("task exited")
                    if err != nil {
                        print(err!)
                    }
                }
            )
        }
    }

    // Send a request to the Go binary, unless another request is waiting.
    func publish(type: String, id: String, data: String) {
        if isWaiting {
            print("Publish request ignored.  Waiting for previous request to finish ...")
            return
        }
        isWaiting = true
        Task {
            await self.publishAndWait(type: type, id: id, data: data)
            isWaiting = false
        }
    }

    // Make up to five attempts, and print the error of the last.
    func publishAndWait(type: String, id: String, data: String) async {
        for attempt in 1...5 {
            do {
                return try await self.publishAndWaitThrows(type: type, id: id, data: data)
            } catch {
                if attempt == 5 {
                    print(error)
                }
            }
        }
    }

    func publishAndWaitThrows(type: String, id: String, data: String) async throws {
        let message = try await self.pm.publishLocal(
            self.pm.encodeJSONAndEncrypt(TypeIDAndData(type: type, id: id, data: data)),
            port: self.port,
            path: "/request",
            bearerToken: self.pm.bearerToken
        )

        // Update self.items.
        if let updateItems: [Item] = try? self.pm.decryptAndDecodeJSON(
            data: message,
            auth: self.pm.authTimestamp
        ) {
            for v in updateItems {
                if let row = self.items.firstIndex(where: { $0.id == v.id }) {
                    self.items[row] = v
                } else {
                    self.items.append(v)
                }
            }
        }
    }
}
```

The code, and its variant without encryption below, were compiled against
the package with Swift 6.4, without warnings.

`PollManager` provides the following.

- `PollManager(encrypted:)` makes a random 256-bit `SymmetricKey`, stored
  in `key`, and a bearer token of 32 random bytes in base64, stored in
  `bearerToken`. With `encrypted: false`, it makes no key.
- `subscribeWithBinary` starts the binary with `processManager`, writes
  `credentialsLine()` to the binary's standard input each time the binary
  starts, and passes the binary's output to `standardOutput`. With a
  `pingTimeLimit` above 0, it calls `pingTimeout` when the binary has
  written no output for that time.
- `encodeJSONAndEncrypt` encodes a value as JSON and encrypts it, with the
  current time as the additional data. It returns an `EncryptedMessage`.
- `publishLocal` sends any `Encodable` value as JSON in a POST to
  `http://127.0.0.1` at the given port and path, and returns the body of
  the response. It throws if the status is not 200. `publishWithURL` does
  the same for any URL.
- `decryptAndDecodeJSON` decrypts a response and decodes it, after the
  `auth` function has accepted its additional data. `authTimestamp` is such
  a function. It accepts a timestamp within 50 milliseconds of the app's
  clock that is later than that of the last message accepted.
  `authTimestampThrows` gives the reason for a refusal.
- `EncryptedMessage.seal` and `EncryptedMessage.open` encrypt and decrypt
  with a key of the caller's choice.
- `currentTimestampData`, `objectAsString`, `randomOpenPort`,
  `systemArchitecture` and `exitAppIfAlreadyOpen` are helpers for the
  above.

### Without encryption

To send messages without encryption, or with encryption of your own, make
two changes in the app. The binary needs no change, because it sends and
receives plain JSON when the line on its standard input has no key.
Replace the declaration of `pm` with the following.

```swift
@ObservedObject var pm: PollManager = PollManager(encrypted: false)
```

Replace `publishAndWaitThrows` with the following.

```swift
func publishAndWaitThrows(type: String, id: String, data: String) async throws {
    let message = try await self.pm.publishLocal(
        TypeIDAndData(type: type, id: id, data: data),
        port: self.port,
        path: "/request",
        bearerToken: self.pm.bearerToken
    )

    // Update self.items.
    if let updateItems = try? JSONDecoder().decode([Item].self, from: message) {
        for v in updateItems {
            if let row = self.items.firstIndex(where: { $0.id == v.id }) {
                self.items[row] = v
            } else {
                self.items.append(v)
            }
        }
    }
}
```

The bearer token then becomes the only check on a request, and the
messages are not protected (see [Limitations](#limitations)).

## Testing

Build the package and run the Swift tests with the following commands.

    swift build
    swift test

The Swift tests check the following:

- `authTimestampThrows` names a timestamp ahead of the clock
  `timestampInFutureError`, one behind it `timestampInPastError`, a
  repeated one `timestampExpired`, and text that is not a number
  `timestampInvalidFormat`;
- CryptoKit gives the same ciphertext as Go for a fixed key, nonce and
  message, which the Go tests also check, and decodes the JSON that Go
  writes;
- a changed ciphertext, tag, nonce or additional data, or another key, is
  refused, and each message has a new nonce;
- the line written to the standard input holds a 32-byte key and a
  32-byte token, or only the token without encryption;
- in the end-to-end tests, the app starts the committed binary for the
  Mac's architecture, sends it an encrypted request that it decrypts, and
  decrypts its encrypted response. They also check that a wrong bearer
  token and another key are refused, that the key and the token are not
  among the binary's arguments, and that the binary works without
  encryption. The end-to-end tests are skipped when the binary is missing.
  On an Apple-silicon Mac with macOS 27, they passed in 30 runs of 30.

Check and test the example Go binary with the following commands. The
tests check the same fixed example as the Swift tests, the reading of the
line on the standard input, the refusal of changed messages, of a repeated
request and of a wrong bearer token, and an exchange of encrypted messages
in both directions with the binary's HTTP handler. One test reads the
items in a long poll while other requests change them, and the race
detector checks that it holds the lock.

    cd gobinary
    go vet ./...
    go test ./...
    go test -race ./...

The commands were run with Go 1.26.11 and Go 1.27.1. `go vet` prints two
warnings from the C compiler about the cgo code of
`github.com/shoenig/go-m1cpu`, a dependency of `appexit`, and exits with
status 0.

## Limitations

- **The buttons are disabled for most of the time.** The example's polling
  request sets `isWaiting` for as long as the binary holds it, and
  `publish` ignores a request while `isWaiting` is set. As the binary
  answers every 1.25 seconds and the app starts the next poll within 100
  milliseconds, the buttons are enabled for at most 100 milliseconds in
  each 1.25 seconds.
- **An item that the binary removes stays in the app.** The example adds and
  updates items from each response, but removes an item only when its own
  button deletes it.
- **Late responses are dropped without an error.** `authTimestamp` refuses
  a response whose timestamp is more than 50 milliseconds from the app's
  clock, or not later than that of the last one accepted. The example
  ignores it. The Go binary applies the same rule to requests.
- **The ping timeout follows the binary's output, not its responses.**
  `pong` is called for each chunk of the binary's standard output. The
  timer is scheduled on the run loop of the thread that calls
  `subscribeWithBinary`, so it fires only if that thread runs a run loop.
  The example calls it from a Swift task, whose thread runs none.
- **The key lives as long as the `PollManager`.** The same key and token
  are given to the binary on each restart. With random 12-byte nonces, NIST
  SP 800-38D allows at most 2^32 messages under one key. An app that sends
  a message every 100 milliseconds would reach that number after more than
  13 years.
- **The key is in the memory of both processes.** A program that can
  debug the app or the binary, such as one run by an administrator, can
  read the key and the token.
- **The binary waits for its standard input.** It reads the line before it
  listens. Run from a terminal, it waits until a line is typed, and it
  exits with status 1 if the input ends without a valid line.
- **Without encryption, nothing protects the messages.** The requests, the
  responses and the bearer token travel in plain text over the loopback
  interface, where a program with administrator rights can capture them.
- **A port can be taken before the binary binds it.** `randomOpenPort`
  checks the port, and another program can take it before the binary
  starts. The binary then panics, and the app restarts it with the same
  port, again and again.
- **The binaries need macOS 12 or later.** They are built with Go 1.26,
  which supports macOS 12. A binary built with a later version of Go does
  not run on macOS 12.
- **The binaries depend on Go 1.26.** Go 1.26 is the last Go that supports
  macOS 12. When Go 1.28 is released, Go 1.26 no longer receives security
  fixes, and a binary for macOS 12 cannot be built with a later Go.
- **Nothing has been run on macOS 12 itself.** The binaries were built for
  macOS 12.0 and checked with `otool`, and the tests ran on macOS 27.
- **The amd64 binary was not run.** It was built and checked with `otool`,
  but the Mac on which it was built has no Rosetta, so the end-to-end tests
  ran only the arm64 binary.
- **The limitations of SwiftProcessManager apply.** In particular, the
  binary's output arrives in chunks rather than lines.
- **There is no audit.** The package is used at the user's own risk, and
  the author accepts no liability for its use.

## Format

The following describes the messages between the app and the example
binary in `gobinary`. A binary of the developer's own must follow the same
rules to work with the example app.

The binary takes the following arguments, and exits if either is missing:

- `-pid=N`, the app's process identifier, so that the binary exits when the
  app exits;
- `-port=N`, the port on which the binary listens.

The first line of the binary's standard input is a JSON object with the
following keys, followed by a newline or the end of the input:

- `key`, the 32-byte AES-256 key in standard base64 with padding, which is
  left out for messages without encryption;
- `token`, the bearer token, which is 32 random bytes in standard base64
  with padding.

An example of the line is the following.

    {"key":"AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8=","token":"q83vEjRWeJq83vEjRWeJq83vEjRWeJq83vEjRWeJq80="}

The binary exits with status 1 if the line is missing, is not JSON, has no
token, or has a key that is not 32 bytes long. It then listens on
127.0.0.1 at the given port, and prints a line that starts with
`Listening on`. It accepts a POST to `/request` only from 127.0.0.1 and
only with the header `Authorization: Bearer TOKEN`.

With a key, the body of each request and of each response with content is
an encrypted message, which is a JSON object with the following keys,
each in standard base64 with padding:

- `nonce`, 12 random bytes, new for each message;
- `ciphertext`, the AES-256-GCM ciphertext followed by the 16-byte tag;
- `additionalData`, the time of sending in milliseconds since 1970, as
  decimal text, which AES-256-GCM authenticates but does not encrypt.

An example, with the key above, the nonce `AAECAwQFBgcICQoL` and the
plaintext `{"Type":"ping","ID":"","Data":"[]"}`, is the following.

    {"nonce":"AAECAwQFBgcICQoL","ciphertext":"PCCCYrWA4CGvMf7l1stUT8qSpQ7SWXNefAaR5D9TIulcMtNdrZjKcZ1mLmeuzeljIWm1","additionalData":"MTcwMDAwMDAwMDAwMA=="}

Each side refuses a message whose timestamp is not later than that of the
last message that it accepted, or differs by more than 50 milliseconds
from its clock. So that this rule refuses only repeated messages, each side
makes the timestamps of the messages that it sends strictly increasing: a
message sent in the same millisecond as the one before it carries that
message's timestamp plus one. The binary starts with the millisecond
before the one in which it started as the last timestamp accepted, so that
a request made as it starts is accepted and a request from before it
started is refused. Without a key, the bodies are the plaintext JSON.

Decrypted, a request is a JSON object with the keys `Type`, `ID` and
`Data`. The binary handles the following types.

| `Type` | Request | Response |
| --- | --- | --- |
| `ping` | `Data` is the app's list of items, as a JSON string | the items that differ in `ID` or `Status` from the app's list, encrypted, sent when there are any, or every item at once if the app's list is empty |
| `addItem` | no other fields | status 200 with an empty body |
| `deleteItem` | `ID` is the item's number as a string | status 200 with an empty body |

A list of items is a JSON array of objects with the keys `ID`, `Error`,
`Name`, `Status` and `Progress`. A refused or failed request gives status
400, 403 or 500.

## Licence

The package is released under the MIT licence. The terms are in
[LICENSE](LICENSE).
