# SwiftPollManager

SwiftPollManager is a Swift package that runs a Go program inside a native
macOS SwiftUI app, as an alternative to an Electron app or a GUI toolkit.
The app starts the Go program as a bundled binary, and the two communicate
by [HTTP long polling](https://en.wikipedia.org/wiki/Push_technology#Long_polling)
on the local machine. The messages can be encrypted with
[imclaren/SwiftKeyExchange](https://github.com/imclaren/SwiftKeyExchange)
in the app and [imclaren/keyexchange](https://github.com/imclaren/keyexchange)
in the Go program. The binary is run with
[imclaren/SwiftProcessManager](https://github.com/imclaren/SwiftProcessManager).
An example Go program is in `gobinary`.

## Purpose

The interface of an app can be written in SwiftUI while its work is done in
Go. The app then needs to start the Go program, agree a key with it, and
receive its updates as they happen. `PollManager` does this as follows.

- The app makes a key pair, and passes its process identifier, a port and
  its public key to the binary as arguments, in the form `-key=value`.
- The binary prints its own public key to standard output in a PEM block,
  and listens for HTTP requests on the port. The app reads the key from the
  output, so that both sides hold the same shared secret.
- The app sends each request as an HTTP POST to `http://127.0.0.1:PORT`,
  encrypted, with its public key as the bearer token.
- To receive updates, the app sends a request that the binary holds open
  until it has something new, and then answers. The app sends the next such
  request as soon as the answer arrives, so updates reach it as they
  happen.
- Each message carries the time of sending as its additional data, and each
  side refuses a message that is late or older than the last one that it
  accepted.
- The binary exits when the app's process exits. If the binary exits
  first, the app starts it again.

HTTPS between an app and a program on the same Mac needs a certificate that
the app trusts, which is complex to arrange. HTTP is simple, so the package
encrypts the messages themselves instead. The key exchange is described in
SwiftKeyExchange.

[imclaren/SwiftStreamManager](https://github.com/imclaren/SwiftStreamManager)
does the same over WebSockets. On a laptop that is often put to sleep and
woken, its WebSocket connection can fail after a long time. This package
was written to avoid that problem.

## When to use it and when not to

Use it when all of the following are true:

- the app runs on macOS and can bundle a Go binary;
- the binary needs to send updates to the app as they happen;
- the Mac may be put to sleep and woken often.

Do not use it in these cases:

- **iOS.** The package declares iOS 13, but it does not build for iOS,
  because `PollManager` uses `ProcessManager`, which exists only on macOS.
- **A server on another machine.** The example binary accepts requests only
  from 127.0.0.1, and the keys are exchanged through process arguments and
  standard output.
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

The package declares macOS 10.15 or later. It depends on the `main`
branches of SwiftProcessManager and SwiftKeyExchange.

Build the example Go binary for both Mac architectures with the following
commands. They need Go 1.24 or later.

    git clone https://github.com/imclaren/SwiftPollManager
    cd SwiftPollManager/gobinary
    GOOS=darwin GOARCH=amd64 go build -o gobinary-darwin-amd64 && GOOS=darwin GOARCH=arm64 go build -o gobinary-darwin-arm64

The repository also holds copies of both binaries, built in March 2024
from an earlier version of `gobinary.go`, which the commands above
replace. Drag `gobinary-darwin-amd64` and `gobinary-darwin-arm64` into the
Xcode project, so that they are copied into the app bundle.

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

        // Add the binary's arguments.
        self.pm.processManager.addPIDAsArgument("pid")
        self.pm.processManager.addArgument("token", value: self.pm.kes.LocalPublicKey())
        self.pm.processManager.addArgument("port", value: port)

        Task(priority: .medium) {

            // Run the Go binary.
            await self.pm.subscribeWithBinary(
                binURL: Bundle.main.url(forResource: binName, withExtension: nil)!,
                withRetry: true,
                withPEMWatcher: true,
                pingTimeout: {
                    print("ping timeout")
                },
                standardOutput: { output in
                    print(output)

                    // Start long polling when the binary first writes output.
                    if self.isFirstRun {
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
            self.pm.kes.encodeJSONAndEncrypt(
                TypeIDAndData(type: type, id: id, data: data),
                additionalData: self.pm.keyExchangeCurrentTimestampData()
            ),
            port: self.port,
            path: "/request",
            bearerToken: self.pm.bearerToken
        )

        // Update self.items.
        if let updateItems: [Item] = try? self.pm.decryptAndDecodeJSON(
            data: message,
            kes: self.pm.kes,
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

The code was compiled against the package with Swift 6.4, without
warnings.

`PollManager` provides the following.

- `PollManager(_:)` makes a key store with the function given, which by
  default is `KeyExchange_Curve25519_SHA256_HKDF_AESGCM`, and sets
  `bearerToken` to the store's public key.
- `subscribeWithBinary` starts the binary with `processManager` and passes
  its output to `standardOutput`. With `withPEMWatcher: true`, it reads the
  binary's public key from that output, and restarts the binary if the key
  cannot be used. With a `pingTimeLimit` above 0, it calls `pingTimeout`
  when the binary has written no output for that time.
- `publishLocal` sends any `Encodable` value as JSON in a POST to
  `http://127.0.0.1` at the given port and path, and returns the body of
  the response. It throws if the status is not 200. `publishWithURL` does
  the same for any URL.
- `decryptAndDecodeJSON` decrypts a response and decodes it, after the
  `auth` function has accepted its additional data. `authTimestamp` is such
  a function. It accepts a timestamp within 50 milliseconds of the app's
  clock that is later than that of the last message accepted.
  `authTimestampThrows` gives the reason for a refusal.
- `keyExchangeCurrentTimestampData`, `objectAsString`, `randomOpenPort`,
  `systemArchitecture` and `exitAppIfAlreadyOpen` are helpers for the
  above.

`KeyExchange_Curve25519_SHA384_HKDF_AESGCM` and
`KeyExchange_Curve25519_SHA512_HKDF_AESGCM` also exist, but stores made with
them cannot encrypt (see the limitations of SwiftKeyExchange).

### Without encryption

To send messages without encryption, or with encryption of your own, make
two changes. In `gobinary.go`, replace the two calls of `keyexchangeStore`
with the plain JSON calls that the comments above them give. In the app,
replace `publishAndWaitThrows` with the following.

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

The bearer token then becomes the only check on a request (see
[Limitations](#limitations)).

## Testing

Run the Swift tests with the following command.

    swift test

The package has one test, which is empty, so the command checks only that
the package and its dependencies build.

Check that the example Go binary builds with the following commands.

    cd gobinary
    go build -o /dev/null .

`go vet` is not part of the checks, because it reports three
self-assignments in `gobinary.go`.

## Limitations

- **The example binary can stop with a fatal error.** Its handler for
  `ping` reads the map of items without the lock, while a timer changes the
  map every 1.25 seconds. Go may then stop the binary with "concurrent map
  read and map write", and the app restarts it.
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
  ignores it. The Go binary applies the same rule to requests. In both, the
  errors for a timestamp ahead of the clock and behind the clock are named
  the wrong way round.
- **The ping timeout follows the binary's output, not its responses.**
  `pong` is called for each chunk of the binary's standard output. The
  timer is scheduled on the run loop of the thread that calls
  `subscribeWithBinary`, so it fires only if that thread runs a run loop.
  The example calls it from a Swift task, whose thread runs none.
- **The bearer token is not a secret.** It is the app's public key, passed
  as a command-line argument that other processes of the same user can
  read. With encryption, a request from another process fails to decrypt.
  Without encryption, any such process can send requests that the binary
  accepts.
- **A port can be taken before the binary binds it.** `randomOpenPort`
  checks the port, and another program can take it before the binary
  starts. The binary then panics, and the app restarts it with the same
  port, again and again.
- **The limitations of SwiftProcessManager apply.** In particular, the
  binary is restarted without a delay, and its output arrives in chunks
  rather than lines.
- **There is no audit.** The author has been as conservative as possible
  (see SwiftKeyExchange), but the package is used at the user's own risk,
  and the author accepts no liability for its use.

## Format

The following describes the messages between the app and the example
binary in `gobinary`. A binary of the developer's own must follow the same
rules to work with the example app.

The binary takes the following arguments, and exits if any is missing:

- `-pid=N`, the app's process identifier, so that the binary exits when the
  app exits;
- `-token=KEY`, the app's public key in base64, which is also the bearer
  token;
- `-port=N`, the port on which the binary listens.

The binary then prints its public key in a PEM block of type `PUBLIC KEY`
and listens on `localhost` at the given port. It accepts a POST to
`/request` only from 127.0.0.1 and only with the header
`Authorization: Bearer KEY`.

The body of each request is an encrypted message of SwiftKeyExchange, as
JSON, whose additional data is the time of sending in milliseconds since
1970, as text. Decrypted, it is a JSON object with the keys `Type`, `ID`
and `Data`. The binary handles the following types.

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
