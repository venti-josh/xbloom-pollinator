# xBloom Pollinator: design

2026-12-26. Status: approved by the owner.

## Intent

The owner has an xBloom Studio coffee machine. Two things annoy him today:

1. Uploading and managing recipes in the official phone app is inconvenient.
2. The app's Bluetooth connection to the machine is inconsistent.

He has a Raspberry Pi Zero WH and wants it to sit next to the machine as
his own always-on Bluetooth link, with a better way to manage recipes on
top of it.

## What gets built

A small service on the Pi Zero that holds the machine's single Bluetooth
connection and serves a web page on the home network. From any phone or
laptop on the Wi-Fi, the owner opens `http://xbloom.local` and can:

- see whether the Pi is connected to the machine, and what the machine is
  doing (idle, brewing, done, off or asleep, error)
- keep a library of recipes: create, edit, duplicate, delete, with history
- import a recipe from an xBloom share link
- put a recipe on the machine's dial (preset A, B or C), where it stays
  permanently, and see what is on the dial now, read from the machine
  itself if a way can be found (see Reading the dial)
- brew any recipe from the page with a Brew button, at any time, and
  cancel a running brew
- release the machine so the official app can connect, and take it back

The same service is also an MCP server, so the owner's agents (Claude Code and
others on his network) can do the same things: read and write the recipe
library, see machine status, see and set the dial presets, and
start or cancel a brew (subject to the agent brew rule below).

## Goals

- The link is there when he wants it: the Pi connects at boot, reconnects
  after a drop without anyone touching it, and the page always shows the
  real link state.
- Managing recipes is faster than in the app: a form on a real screen,
  validated before anything is sent.
- Runs unattended on the Pi Zero WH (ARMv6, 512 MB, one core): survives
  power loss, starts by itself.

## Non-goals

- Relaying the official app through the Pi. The machine accepts one
  Bluetooth connection; the Pi replaces the app as its holder.
- Access from outside the home network, accounts, or a login.
- Home Assistant, NFC recipe cards.
- Syncing recipes to the xBloom cloud account (the library supports it;
  it can be added later).
- Scheduled brews.

## Anti-goals

- **Hot water by accident.** A brew must never start from a stray tap, a
  page reload, a retry or a reconnect. Start is its own explicit action
  with a confirmation; putting a recipe on the dial never starts one.
- **A machine left hung.** The library reports that writing a single dial
  preset leaves the machine stuck showing RETRY; presets are always
  written as a set of three.
- **A page that lies.** Never show "connected" or "sent" unless the
  machine acknowledged it.
- **Losing recipes.** An edit or delete is always recoverable.

## Constraints

- Hardware: Raspberry Pi Zero WH. ARMv6 means no Node, no Docker images in
  practice, and nothing that can't be built for ARMv6. 512 MB RAM and one slow core: one process, no build step.
- **Own code.** The owner wants this to be his own implementation, not a
  wrapper around an existing xBloom project. The community projects
  (`xbloom-ble`, `xbloom-api-doc`, `xbloom-hub`, `xbloom-mcp`) are
  reference and inspiration only: read them to learn the protocol, don't
  depend on them or copy their code. My reading of his message: this is
  about xBloom projects; general-purpose libraries (a Bluetooth library,
  a web framework, the MCP SDK) are fine.
- The protocol is unofficial and reverse-engineered by others, verified
  by them on firmware V12.0D.500 only. A firmware update may break it;
  the official app remains the fallback.
- Nobody is known to have driven an xBloom from a Pi Zero W. That is the
  first thing to prove (see Order of work).
- No authentication, so the service listens on the home network only.

## Approaches

1. **Pi does it all (picked by the owner).** The Pi uses its own radio and
   our own protocol code, and serves the page. Uses the hardware he has; needs no
   other always-on computer. Risk: unproven on a Pi Zero.
2. **Existing hub (xbloom-hub).** An open-source hub that already owns the
   link and has a dashboard. It needs an always-on Docker host plus an
   ESP32 as the radio, leaves the Pi Zero unused, and has no in-page
   recipe editor. Kept as the fallback if approach 1 fails on the hardware.
3. **Home Assistant integration.** Has a recipe library and brew control,
   but needs Home Assistant, which the Pi Zero can't run. Dropped.

## Decided by the owner

- Approach 1.
- An MCP server for his agents (added 2026-12-26, after the approach was
  picked).
- His own implementation, with the open-source projects as inspiration
  only (same day).
- Recipes stay on the machine permanently. He first chose a Brew window
  of a few minutes, then said "it should hold for longer ... just be
  stored permanently in the auto mode or something". So:
  - **Sending a recipe means putting it on the dial** (Auto mode preset
    A, B or C), where it stays until he replaces it and can be brewed at
    the machine with no Pi, phone or app involved.
  - The dial holds three recipes. The machine can't report what is in
    its presets and they must be written three at a time, so the Pi
    remembers what it put in A, B and C, shows that on the page, and
    rewrites all three whenever one changes. Presets changed from the
    official app make the Pi's record wrong; the page says so and
    offers "Write all three again".
  - **Brew on the page has no time window** (my reading of his words):
    he picks A, B or C, or any recipe in the library, confirms cup and
    water, and the Pi sends that recipe and starts it. The Pi holds the
    recipe, so nothing has to stay armed on the machine. This replaces
    "start is never bundled with loading": the confirmed Brew tap is the
    one action that does both, and nothing else starts a brew.

## How it's made (my calls, the owner hasn't weighed in)

- **Go (decided by the owner)**, built on the Mac for the Pi Zero's ARMv6
  chip and copied over as one binary. Raspberry Pi OS Lite (32-bit), one
  process under systemd, restarted on failure. If the Go Bluetooth
  library fails step 1 on the Pi for a reason that can't be fixed, the
  fallback is Python with `bleak`, and that goes back to the owner first.
- **Our own protocol module**, written from the public protocol
  reference and checked against the real machine: frame encoding and
  decoding, recipe payload, load, start, cancel, dial presets, status.
  It is pure functions over bytes, tested without a machine, and kept
  apart from the Bluetooth transport (the `tinygo.org/x/bluetooth` library,
  which talks to BlueZ on the Pi and CoreBluetooth on the Mac) so a firmware
  change is fixed in one place. Where the references disagree or are
  silent, the machine decides: capture what it sends and write it down
  in `docs/protocol.md`.
- **One link owner.** A single goroutine owns the Bluetooth connection;
  the web handlers send it commands and read its state. It reconnects with
  backoff, and stops trying while "released" to the app.
- **Web: Go's standard `net/http` and `html/template`, server-rendered
  HTML, a little plain JavaScript, all embedded in the binary.** No
  frontend build. Live status over server-sent events or polling.
- **Recipes as YAML files** in our own format (named after what the owner
  sees in the app: dose, grind, ratio, pours with volume, temperature,
  pattern, pause), in a directory
  that is a git repository; each save or delete is a commit. History and
  undo come from git; backup is copying a folder.
- **Brew start guard.** The page asks "Cup and water in place?" above the
  Brew button, and the tap on Brew is the answer: there is no box to tick
  (decided by the owner on 2026-12-27). The request carries a one-time
  token so a repeat or reload can't start a second brew; Brew is refused
  while the machine is brewing, off or in an error state. Cancel is always one tap.
- **One core, two front ends.** The page and the MCP server are thin
  layers over the same internal functions (library, link owner, brew
  guard), so a rule enforced for one holds for the other.
- **MCP over HTTP on the Pi**, at `http://xbloom.local/mcp`, so any agent
  on the network connects with one URL and nothing to install. If the MCP
  SDK won't run on ARMv6 (checked in step 1), the fallback is a small
  MCP adapter on the Mac that calls the Pi's JSON API; the tools are the
  same either way.
- **MCP tools:** `machine_status`, `list_recipes`, `get_recipe`,
  `save_recipe`, `delete_recipe`, `import_share_link`, `get_dial`,
  `set_dial_presets`, `start_brew` (takes a recipe), `cancel_brew`. Every agent write to
  the library is a git commit marked as made by an agent.
- **Agent brew rule (decided by the owner):** `start_brew`
  refuses unless the call states that a person confirmed cup and water
  are in place, its description tells the agent to ask first, and a
  setting on the page turns agent starts off entirely.
- **A start is confirmed from the machine's own telemetry**, never
  assumed from the command having been sent.
- **Machine off or asleep is a normal state**, not an error: the page
  says "Machine off or asleep", and the Pi keeps retrying forever with
  backoff. Step 1 records what the machine does when it sleeps and
  whether a held link keeps it awake; if it does, the link owner
  disconnects when idle and reconnects on demand, and the pass bar
  changes to "connects within a few seconds, every time".
- **Machine mode.** The service leaves the machine in the mode it found
  it in where the machine reports that, otherwise in Auto (the A/B/C
  dial) after a preset write. Step 1 checks whether a recipe loads in
  Auto mode; if not, "send" switches mode first. The references use one
  state code for both "brew complete" and "sitting in the Auto
  selector", so "done" is shown only after a brew this service watched.
- **Release to the app** lasts until the owner taps "Take back", or two hours,
  whichever is first; it survives a Pi restart; the page shows "Released
  to the app since 14:02" the whole time. The timer can be switched off.
- **`xbloom.local`** via the Pi's hostname and mDNS.
- **Development on the Mac.** Driving the machine from macOS is itself
  unproven, so it is checked on day one alongside the Pi; if it fails,
  development runs against the Pi over SSH. If it works, the
  service is built and tried against the real machine from the Mac, with
  a fake machine for automated tests. The Pi is the deploy target.
- **Deploy** by a script over SSH: build for ARMv6, copy the binary,
  restart the service.
- **MCP** uses the official Go SDK.

## Order of work

1. **Prove the Pi.** On the Pi Zero: run a minimal Go program of our own that
   includes the Bluetooth library and the MCP SDK, and with it
   find the machine, connect, read its
   status, load one recipe, and hold the link for an hour. If this
   fails for a reason that can't be fixed, stop and return to the owner with
   approach 2. Nothing else is built before this passes.
2. Protocol module, complete and tested, with `docs/protocol.md`.
   Includes finding how to read what is stored on the dial (see
   "Reading the dial" below).
3. Link owner with reconnect, status, release/acquire; fake machine; tests.
4. Recipe library and the page: list, editor, history, share-link import.
5. Dial presets and the Pi's record of them, Brew with its guard, Cancel.
6. MCP server over the same core; register it in Claude Code on the Mac.
7. Install on the Pi as a service; deploy script; a short README.

## Reading the dial

The owner expects the page to show what is actually stored on the machine's
dial, not only what the Pi last wrote. No known project has found how,
so this is a goal with real effort behind it, tried in this order:

1. **Ask the machine.** Record everything it sends when it connects,
   when the dial is turned, when a preset is selected and when presets
   are written; then try the read-only command codes next to the preset
   write. Never send a code whose effect is unknown while water or
   beans are loaded.
2. **Watch the official app.** Record the app's Bluetooth traffic while
   it opens its preset screen, and see whether it asks the machine or
   only shows its own copy. This needs the owner's phone for about ten
   minutes (Apple's Bluetooth logging profile on an iPhone, or the
   Bluetooth snoop log on Android).
3. **Ask the xBloom account.** If the app keeps the presets in the
   cloud account, read them from there with the owner's sign-in. This shows
   what the app thinks is stored, which is right unless the presets
   were changed some other way.

If one of these works, the page shows the stored presets as recipes
(with "Save to library" for any the Pi doesn't know), and the Pi's own
record becomes a cache. If none does, say so plainly to the owner with what
was tried, and keep the Pi's record with "Write all three again".

## Needed from the owner

- The Pi Zero flashed with Raspberry Pi OS Lite (32-bit), on his Wi-Fi,
  hostname `xbloom`, SSH enabled with his Mac's key. (Raspberry Pi Imager
  sets all of this at flash time.)
- The Pi powered within a metre or two of the machine.
- The official app closed, or its Bluetooth off, while the Pi holds the link.
- Being at the machine for the first load and the first brew.

## Left to the builder

- Page layout and wording, within the owner's UI taste.
- The exact status states, taken from what the machine reports.
- Backoff timings, log format, file layout.
- Which recipe fields the editor exposes and their valid ranges, taken
  from the protocol reference and the machine.
- How share-link import fetches a recipe (the references show a public
  endpoint); if it turns out to need the account, drop it and say so.
