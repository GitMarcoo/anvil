# Anvil for iPhone, iPad and Mac

A native SwiftUI app for your own Anvil server, one codebase for iOS and macOS.

- **Start:** type what the agent should do, pick a repository (a new workspace)
  or an existing workspace (a new session on its own branch), pick Claude Code,
  Codex, OpenCode or Gemini, and press **Start**. Anvil starts the sandbox and
  the agent on the server. Claude Code sessions then show up in the Claude app
  under Code (with Remote Control on); for Codex, press **Pair phone** in the
  session. On a Mac, ⌘N jumps to the task field and ⌘↩ starts.
- **Workspaces:** your workspaces and their sessions with their state
  (working, active, needs you, sleeping). Tap one to open it.
- **Dashboard:** the full Anvil dashboard (terminals, preview, review), signed
  in with the same token, so there is no second sign-in.
- **Account:** who you're signed in as, and Disconnect.

The app signs in with a personal access token: in the Anvil dashboard, open
Settings → Your account → New access token. It's kept in the Keychain.

## Build and install

You need a Mac with Xcode 16 or later and [XcodeGen](https://github.com/yonaskolb/XcodeGen):

```bash
brew install xcodegen
cd apps/apple
xcodegen            # writes Anvil.xcodeproj from project.yml
open Anvil.xcodeproj
```

In Xcode, select the **Anvil** target → Signing & Capabilities and choose your
team (a free Apple ID works for your own devices). Then:

- **iPhone or iPad:** connect the device, select it as the run destination and
  press Run. With a free Apple ID the app has to be reinstalled every 7 days; a
  paid developer account removes that limit and allows TestFlight.
- **Mac:** select **My Mac** and press Run, or Product → Archive → Distribute
  App → Copy App to put **Anvil.app** in Applications.

### Without building it yourself

On GitHub, the **Apple app** workflow (`.github/workflows/apple.yml`) builds the
app for the iOS Simulator and for macOS on every change to `apps/apple`, and
uploads an ad-hoc signed **Anvil-macOS.zip** as a build artifact. For a
release tag the zip is also attached to that GitHub release. Unzip it, move
Anvil.app to Applications, and open it with right-click → Open the first time
(it isn't notarized). Installing on an iPhone still needs Xcode and your Apple
ID, or TestFlight with a paid developer account.

## Server requirements

- An Anvil version with the app endpoints: `startAgent` on `POST /sessions`,
  `start` on `POST /sessions/{id}/threads`, and `POST /auth/app-session`. With
  an older server, Start creates the workspace but the agent waits until its
  terminal is opened, and the Dashboard tab asks you to sign in.
- Your phone must reach the server, for example on your network or over a VPN
  such as Tailscale. Plain HTTP is allowed for self-hosted servers; HTTPS is
  recommended.

Without a Mac, install the web app instead: open Anvil in Safari and choose
Share → Add to Home Screen. It opens on the same Start screen.
