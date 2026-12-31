# xBloom Pollinator

> **This pours near-boiling water, and it can be started from another room.**
> Anyone on your home network can open the page and start a brew. Before each
> one, someone has to look: cup in place, water in the tank, nobody's hands or
> children near it. If anything looks wrong,
> [stop it at the machine](#stop-it-at-the-machine).
>
> **It speaks an unofficial protocol.** People worked it out by watching the
> official app. It has been tried with firmware `V12.0D.500` only. A firmware
> update can break it, or change what a command does.
>
> This project has no connection to xBloom. It comes with no warranty. You use
> it at your own risk, and that of your machine.

A small program for a Raspberry Pi that stays connected to an xBloom Studio
coffee machine over Bluetooth. It gives you a page at `http://xbloom.local` for
your phone or laptop.

**It is new, and parts of it have not met a real machine yet.** Please read
[what has been tried](#what-has-been-tried-on-a-real-machine-and-what-hasnt)
before you rely on it.

## What it does

- Shows whether the machine is connected and what it is doing.
- Keeps your recipes: write, change, duplicate and delete them, and go back to
  any earlier version.
- Reads a recipe from an xBloom share link.
- Puts three recipes on the machine's dials A, B and C.
- Keeps a record of every brew: the recipe as it was, the water and the cup over
  time, and what you thought of the coffee.
- Starts a brew from the page, after asking whether cup and water are in place,
  and cancels one.
- Lets go of the machine so that the xBloom app can connect, and takes it back.
- Lets AI agents on your network do most of this too, over
  [MCP](https://modelcontextprotocol.io).

Your recipes stay on the Pi. It asks xBloom's servers for something only when a
share link is imported.

## What you need

- An xBloom Studio. To check its firmware, see
  [Check the machine first](#check-the-machine-first).
- A Raspberry Pi Zero W or WH, its power supply and a memory card. The program is
  built for this model's old processor (ARMv6). It runs on a Zero W; no other
  model has been tried.
- A place for the Pi within a metre or two of the machine.
- A Mac or Linux computer with [Go](https://go.dev/dl/) (the version in
  [go.mod](go.mod) or newer), git, ssh and curl.
- A home network you trust. **There is no login.** Addresses outside the home
  network are refused, but everyone inside it can use the page. Never forward a
  port of your router to the Pi.

Get the code:

```sh
git clone https://github.com/venti-josh/xbloom-pollinator.git
cd xbloom-pollinator
```

## Set up the Pi

Use [Raspberry Pi Imager](https://www.raspberrypi.com/software/) to write the
memory card.

1. Choose your model, then **Raspberry Pi OS Lite (32-bit)**.
2. In the customisation step set:
   - the host name `xbloom`, which makes the address `xbloom.local`;
   - a user name and a password;
   - your Wi-Fi, with the right country. The Pi Zero W knows 2.4 GHz only;
   - your time zone, because the page shows times;
   - SSH switched on, best with your computer's public key.
3. Put the card in the Pi, give it power, and wait a few minutes.

Then see whether you can get in. Use the user name you chose:

```sh
ssh user@xbloom.local
```

If your user name on the Pi is not the one on your computer, write `user@` in
front of `xbloom.local` in every command below, or set it in `~/.ssh/config`.

## Check the machine first

`probe` is a small tool for looking at the connection. It has no command that
starts a brew. The machine takes one Bluetooth connection at a time, so close
the xBloom app first, or switch Bluetooth off on the phone.

From a Mac near the machine (macOS asks whether the terminal may use Bluetooth):

```sh
go run ./cmd/probe scan
go run ./cmd/probe status
```

`status` should end with "machine state decoded: yes". It also shows the
firmware. If that is not `V12.0D.500`, nobody here has tried it. Be careful, and
stay at the machine.

The Pi's own Bluetooth is what counts in the end. To check from there:

```sh
GOOS=linux GOARCH=arm GOARM=6 CGO_ENABLED=0 go build -o probe-pi ./cmd/probe
scp probe-pi xbloom.local:
ssh xbloom.local ./probe-pi status
ssh -t xbloom.local ./probe-pi hold --for 10m
```

`hold` stays connected and counts how often the link drops. If `scan` finds
nothing on a new Pi, its Bluetooth may be switched off:
`ssh -t xbloom.local sudo rfkill unblock bluetooth`.

`probe` hides the machine's serial number and Bluetooth address, so you can show
its output to others, unless you add `--show-private`.

## Install it

```sh
deploy/deploy.sh xbloom.local
```

The script builds the program, copies it to the Pi and starts it. The first time
it also makes a user called `pollinator` for it. It may ask for your password on
the Pi. At the end it checks that the new version answers.

Then open <http://xbloom.local>. If your phone does not find that name, use the
Pi's address, such as `http://192.168.1.20`. If your Pi has another host name, the
page refuses it (403) until you add `--host` and that name to `ExecStart` in
`deploy/pollinator.service` and install again.

The program starts by itself when the Pi does. It does not need the machine to
be on: it keeps looking for it.

## Update it

**Never during a brew.** Get the new code and run the same command:

```sh
git pull
deploy/deploy.sh xbloom.local
```

- It asks the page first. If the machine is brewing or has a recipe loaded, it
  changes nothing.
- If it can't tell, it also stops. Look at the machine. If it is at rest, run it
  again with `--unclear-ok`.
- If the new version does not come up, or crashes within a few seconds, it puts
  the previous one back.
- If the connection to the Pi drops, the Pi finishes by itself. Look at
  <http://xbloom.local/api/version> a few minutes later.

When the program stops, it cancels a recipe that is loaded or about to start. A
brew that is already pouring goes on at the machine.

## Use the page

- **The top** says what the machine is doing. If the page is not sure, it says
  so. Look at the machine then.
- **Brew** asks whether cup and water are in place. Only the button after that
  starts anything. It can take up to 40 seconds to begin.
- **Cancel** is there whenever something is loaded or brewing, or might be. If you
  are next to the machine, stop it there instead.
- **New recipe** starts one with 15 g and 240 ml filled in, which you change to
  your taste, or reads one from a share link. Check an
  imported recipe before you brew it: some of its values are our reading of
  xBloom's format.
- **A, B or C** beside a recipe is the dial it is on. **Dials** changes that.
- **History**, in the menu on a recipe's page, has its earlier versions. Deleted
  recipes can be brought back.
- **Brews**, beside **Recipes**, lists every brew. Each has its own page with
  what was planned beside what was measured, and room for a rating and a note. A
  recipe's page lists its own brews, with what you changed between them in bold.
- **The icon at the top right** opens the settings.

### Stop it at the machine

**Switch the machine off.** That does not depend on this program, the Pi or your
network. Know where you do that before your first brew, and mind the hot water
that is still in the dripper.

The machine may have a gentler way, but we have not tried one and don't know which
control it would be. (Turning the dials of a machine at rest changed nothing.) Look in
xBloom's manual for the Studio: older manuals are for another model with other
controls.

### The three dials

The machine keeps one recipe for each of its dials A, B and C, and you can brew
those at the machine without the Pi. The program always writes all three
together. Others found that the machine hangs, showing RETRY, when it gets only
one or two. So when you change one dial, the other two are written again as they
were.

The machine can't tell the Pi what is on the dials. The page shows what the Pi
wrote last. If you change the dials with the xBloom app, the page does not know.
**Write all three**, under **Dials**, puts that right.

Writing the dials never starts a brew.

A recipe with bypass water or with a single pour can go on a dial, but the page
can't brew it: nobody has tried yet how the machine takes such a recipe from this
program. The list says **Dial only** beside it.

### Give the machine to the xBloom app, and take it back

The machine takes one connection, so the app can't connect while the Pi holds it.

1. Press **Let the xBloom app connect** on the page.
2. Use the app.
3. Close the app, or switch Bluetooth off on the phone.
4. Press **Take it back** on the page.

If you forget the last step, the Pi takes the machine back after two hours. You
can change that time in the settings on the page.

## Connect an agent

For Claude Code:

```sh
claude mcp add --transport http xbloom http://xbloom.local/mcp
```

Other MCP clients that can use an HTTP address need the same one. The client has
to be on your home network.

Agents may:

- see what the machine is doing and what was last written to the dials;
- list, read, write and delete recipes, and read share links. What they change is
  marked in the history, and you can undo it on the page;
- read the records of your brews, and set the rating and the note of one. They
  can't delete a record;
- write the three dials;
- cancel a brew;
- start a brew. The agent has to state that a person has just checked cup and
  water. **The program can't know whether that is true.** An agent also has to
  ask for the machine's status before a brew, and again after each one.

To forbid agents to start a brew, switch off **Agents may start a brew** in the
settings on the page. It is on at first. Agents can't change it. They also can't
give the machine to the xBloom app or take it back.

## Your recipes

They are on the Pi in `/var/lib/pollinator/recipes`: one text file for each, in
a folder that is also a git repository with the history. The settings, and what
was written to the dials, are in `/var/lib/pollinator/state.json`.

### The records of your brews

They are in `/var/lib/pollinator/brews`: one JSON file for each, named by when
the brew began. A file has a copy of the recipe, every weight the machine reported (about
ten a second), its states, and your note and rating. One takes less than 100 kB.
Nothing is ever removed unless you delete a brew on its page, and that can't be
undone.

The machine does not say when a pour begins or ends. The program works that out from
the weight of the water, and says so if it finds another number of pours than the
recipe has.

### Back them up

Once, let your user on the Pi read the folder:

```sh
ssh -t xbloom.local 'sudo usermod -aG pollinator "$USER"'
```

After that, this makes a copy of the recipes, with their history, and of the brews on your
computer:

```sh
ssh xbloom.local tar -C /var/lib/pollinator -czf - recipes brews > xbloom-backup.tar.gz
```

To put a copy back, for example on a new Pi where the program is installed:

```sh
scp xbloom-backup.tar.gz xbloom.local:
ssh -t xbloom.local
# and then on the Pi, when the machine is not brewing:
sudo systemctl stop pollinator
now=$(date +%Y%m%d-%H%M%S)
sudo mv /var/lib/pollinator/recipes "/var/lib/pollinator/recipes.$now"
sudo mv /var/lib/pollinator/brews "/var/lib/pollinator/brews.$now"
sudo -u pollinator tar -C /var/lib/pollinator -xzf - < xbloom-backup.tar.gz
sudo systemctl start pollinator
```

### Edit them by hand

You can change the files while the program runs. Do it as the user `pollinator`,
so that the program can still write them:

```sh
sudo -u pollinator nano /var/lib/pollinator/recipes/morning.yaml
```

```yaml
name: Morning
notes: A little finer in winter.
dose: 15        # grams, 1 to 18
grind: 60       # 1 to 80, or 0 for coffee that is already ground
rpm: 120        # 60 to 120, in steps of 10
# cup: other    # for another cup than the Omni dripper; left out is omni
pours:          # at least one
  - volume: 50  # ml
    temp: 92    # °C, 40 to 95
    pattern: spiral   # spiral, ring or center
    agitate: true     # shake after the pour, with spiral only
    # agitate_before: true  # shake before the pour, with spiral only
    pause: 30   # seconds after the pour
    flow: 3.0   # ml per second, 3.0 to 3.5
  - volume: 190
    temp: 90
    pattern: spiral
    agitate: false
    pause: 0
    flow: 3.0
# bypass:       # water added past the coffee; the ratio doesn't count it
#   volume: 20  # ml, 1 to 127
#   temp: 85
```

A file name is made of small letters, digits and hyphens, and ends in `.yaml`.
The page shows what is wrong with a file that it can't use. The history takes
your change in the next time a recipe is saved or deleted in the program.

## After a firmware update

The xBloom app may offer new firmware for the machine. If you rely on this
program, wait with that. After an update:

1. Take the water and the beans out of the machine. Stay next to it.
2. Switch the program off, so that it also stays off when the Pi restarts:
   `ssh -t xbloom.local sudo systemctl disable --now pollinator`. Then look at
   the connection with `probe status`, as [above](#check-the-machine-first).
3. Run `probe load-example`. It loads a recipe and does not start it. The machine
   should show that a recipe is loaded. Then run `probe cancel`.
4. If all of that works, switch the program on again with
   `ssh -t xbloom.local sudo systemctl enable --now pollinator`, and stay at the
   machine for the first brew and for the first time you write the dials.

If any of it fails, leave the program off and use the xBloom app. Please open an
issue with the output of `probe`.

## When something is wrong

**If the machine does something you don't want,
[stop it at the machine](#stop-it-at-the-machine).** Don't look for the page first.

- **The page does not open.** Write the address with `http://` in front: the page
  has no `https`. Try the Pi's address in place of the name. Look whether the
  program runs: `ssh xbloom.local systemctl status pollinator`.
- **It opens in one browser or in `curl`, but not in another on the same Mac.**
  Chrome then says "This site can't be reached" with `ERR_ADDRESS_UNREACHABLE`.
  macOS is keeping that browser off your home network. Switch the browser on in
  System Settings, under **Privacy & Security**, **Local Network**. Then quit it
  and open it again.
- **"Machine off or asleep", but it is on.** Close the xBloom app on every phone
  and tablet: one of them may hold the connection. Switch the machine off and on.
  Then restart the program:
  `ssh -t xbloom.local sudo systemctl restart pollinator`.
- **"Bluetooth is stuck".** The program ends and starts again by itself. If it
  happens over and over, restart the Pi with `ssh -t xbloom.local sudo reboot`.
- **The Pi has no Bluetooth.** A new Raspberry Pi OS can come with it switched off;
  the install script switches it on. `ssh xbloom.local bluetoothctl show` should say
  "Powered: yes". If it says "no", run
  `ssh -t xbloom.local sudo rfkill unblock bluetooth` and then
  `ssh xbloom.local bluetoothctl power on`. If it finds no controller, restart the
  Pi.
- **The machine shows RETRY.** It did not get all three dials. Switch it off and
  on, then use **Write all three** on the page.
- **The log.** It says when the link comes and goes, and why something failed:

  ```sh
  ssh xbloom.local journalctl -u pollinator -n 100
  ```

  It holds no Bluetooth or network addresses. A recipe's file name can be in it.
  Current Raspberry Pi OS keeps logs in memory, so they are gone when the Pi
  restarts. To keep them, run `sudo raspi-config` on the Pi and choose
  **Persistent** under Advanced Options, Logging. Older releases may write logs to
  the memory card already.
- **The version.** <http://xbloom.local/api/version> shows which one runs.

## Try it without a machine

```sh
go run ./cmd/demo
```

This opens the same page at <http://127.0.0.1:8080> with a pretend machine and
made-up recipes. It uses no Bluetooth and keeps nothing. `--state` starts it in
another situation, such as `--state brewing` or `--state off`. `--help` lists
them.

## What has been tried on a real machine, and what hasn't

Tried on one xBloom Studio with firmware `V12.0D.500`, **from a Mac**, with
`probe`. The program:

- connected;
- read the machine's status;
- loaded a recipe and cancelled it, without brewing;
- held the link for two and a half minutes.

**From a Raspberry Pi Zero W**, also with `probe`: all of the above, holding the
link for an hour without a drop, and waking the machine after it had fallen
asleep.

**The installed service on the Raspberry Pi Zero W**:

- the install script, twice;
- a restart of the Pi: the service came back and connected by itself;
- one whole brew started from the page, from grinding to the lifted cup. The pours
  were as in the recipe: [what was recorded](docs/protocol.md#a-whole-brew).

Not tried on a real machine:

- a brew started by an agent, and **cancelling a brew that grinds or pours**;
- a link that drops during a brew;
- **writing the dials**;
- how the service holds up over days, and its memory use;
- giving the machine to the xBloom app and taking it back;
- recording a brew. How pours are told apart was checked against the weights of
  one real brew, which were taken down once a second.

These parts have been tested only against a pretend machine, which is written
from what others found out and from our own recordings. A real one can behave
differently. Stay at the machine the first time you do any of them.

### Known limits

- **Anyone on your network can use the page**: guests, children, and any device
  on the Wi-Fi.
- **After a restart in the middle of a brew**, the program has forgotten which
  brew it was. It knows only what the machine then says about itself. Such a brew
  can leave two records, each of a part of it.
- **A brew that is started at the machine** is recorded, but the program does not
  know which recipe it is. The record has what was on the three dials.
- **A recipe that someone loaded by hand** may not be noticed. Then the program
  gives the machine to the xBloom app although a recipe is loaded.
- **The dials can't be read back.** The page shows what the Pi wrote last, which
  can be out of date.
- **If the link drops during a brew**, the program can't see or stop it until it is
  connected again. Then it offers Cancel, and starts nothing until the machine has
  finished, was cancelled or has rested for half a minute. It never repeats a
  start.

## How it's built

One Go program, no database and no frontend build.

| Folder | What is in it |
|--------|---------------|
| `cmd/pollinator` | the program for the Pi |
| `cmd/demo`, `cmd/probe` | the page with a pretend machine; the tool for looking at the connection |
| `cmd/import-brew` | makes a record of a brew from logs; it was needed once |
| `internal/app` | puts the parts together, starts and stops them |
| `internal/core` | the rules: what may start a brew, what is on the dials |
| `internal/brewlog`, `internal/recorder` | the records of brews, and what fills them |
| `internal/link` | holds the one Bluetooth connection, through BlueZ on the Pi |
| `internal/protocol` | turns recipes and commands into bytes, and back |
| `internal/recipe`, `internal/library` | the recipe format, and the files with their history |
| `internal/share` | reads xBloom's share links |
| `internal/web`, `internal/mcp` | the page, and the server for agents |
| `internal/fakemachine` | the pretend machine for tests and the demo |
| `deploy` | the install script and its test, and the systemd unit |

Tests:

```sh
go test ./...
bash deploy/deploy_test.sh
```

No test uses Bluetooth.

The service runs as its own user without administrator rights. BlueZ's D-Bus
policy, [`bluetooth.conf`](https://github.com/bluez/bluez/blob/master/src/bluetooth.conf),
lets every user talk to it. Debian 12's copy also names the group `bluetooth`,
so the service is in that group as well.

## Sources and licence

[docs/protocol.md](docs/protocol.md) describes the protocol, and names a source
for every fact. Most of it comes from two projects that worked it out first:
[xbloom-ble](https://github.com/Janczykkkko/xbloom-ble) and
[xbloom-api-doc](https://github.com/matthewnitschke/xbloom-api-doc), which also
passes on findings of [PyBloom](https://github.com/fhenwood/PyBloom). Thank you.
The code here is our own.

[MIT licence](LICENSE). xBloom is a name of its owner, used here only to say
which machine this is for.
