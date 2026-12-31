# The xBloom Studio Bluetooth protocol, as this project understands it

This protocol is unofficial. Other people recovered it by watching the official
app, and a firmware update can change it at any time. Some commands dispense
near-boiling water.

This file is the single source in this repository for payloads, limits, machine
states, notification layout and share links. It is written in our own words;
every fact names where it came from.

## Sources and labels

| Tag | Source |
|-----|--------|
| **[B]** | <https://github.com/Janczykkkko/xbloom-ble> (read at commit `1ce4110`). The file is named after the tag, for example [B protocol.py]. |
| **[A]** | <https://github.com/matthewnitschke/xbloom-api-doc> (read at commit `82fe6d8`). Example: [A command-frame.md]. |
| **[M]** | Measured by this project on its own machine: firmware `V12.0D.500`, from a macOS host on 2026-12-26 and from a Raspberry Pi Zero W on 2026-12-30. Logs are in [captures/](captures/); **[M, unpublished log]** marks what rests on a log that is not there. |
| **[X]** | xBloom's own servers, seen on 2026-12-26: a reply to one public share link, the page it opens and that page's script. Used only under [Share links](#share-links). Not tried on the machine. |
| **[I]** | The official iPhone app writing to the same machine, recorded by this project on 2026-12-30 on the phone, with its owner. The recording held all the phone's Bluetooth traffic, so it is not published. |

[A] also relays facts from <https://github.com/fhenwood/PyBloom> (marked
"PyBloom" below), and [B]'s cloud code says it follows
<https://github.com/cryptofishbug/xbloom-recipe-cli>. We did not read either of
those two ourselves. [A] cites [B] as one of its inputs, so agreement between
[A] and [B] is often one observation, not two.

Every example frame is labelled:

- **captured**: quoted byte for byte from traffic a source says it recorded. We
  checked that each checksum is right.
- **computed**: built by us from the documented layout and checksum. No one has
  shown the machine accepting these exact bytes.

Firmware: [B] and [A] report testing on `V12.0D.500` only, and that is also the
one firmware this project has measured. What carries no [M] has not been checked
here.

Captures added to this repository must have the machine's serial number and
Bluetooth address removed.

## GATT

[B client.py], [B README.md], [A README.md]

| What | UUID |
|------|------|
| Service | `0000e0ff-3c17-d293-8e48-14fe2e4da212` |
| `ffe1`, commands (host writes) | `0000ffe1-0000-1000-8000-00805f9b34fb` |
| `ffe2`, notifications (machine sends) | `0000ffe2-0000-1000-8000-00805f9b34fb` |
| `ffe3`, auxiliary notify, never decoded | `0000ffe3-0000-1000-8000-00805f9b34fb` |

- The machine advertises the service UUID. [B] and [A] say its name starts with
  `XBLOOM`; the name ours advertised to macOS did not [M, unpublished log]. Find it by the service
  UUID.
- No pairing or PIN.
- `ffe1` takes **write without response** only; [B README.md] says a write with
  response is rejected.
- The machine accepts **one** Bluetooth connection. The official app must be
  closed, or its Bluetooth off.
- Order: scan, connect, subscribe to `ffe2`, write to `ffe1`.
- Connecting and subscribing take a second or two. [M, unpublished log]
- The longest write without response the Mac allowed on this connection was 244
  bytes, more than any frame in this file, so each frame goes in one write. [M]

## Frame layout

Both directions use one shape. All numbers are little-endian.

| Offset | Size | Field |
|--------|------|-------|
| 0 | 1 | `0x58` |
| 1 | 1 | `0x01` from the host, `0x02` from the machine |
| 2 | 1 | type: `0x01` command, `0x02` dial command, `0x07` notification |
| 3 | 2 | command code (u16) |
| 5 | 4 | length of the whole frame, header and checksum included (u32) |
| 9 | n | payload |
| 9+n | 2 | checksum |

So length = 11 + n. [A command-frame.md], [A notification-frame.md]

**The command code is 16 bits.** [B protocol.py] describes bytes 3 and 4 of a
command as an 8-bit "cmd" followed by a "sequence" byte (`0x1F` or `0x9E`),
with a 16-bit length and two zero bytes after it. The bytes are identical; we
follow [A] because the decimal codes PyBloom uses match the 16-bit reading
(`41 1F` = `0x1F41` = 8001, `42 1F` = 8002, `47 9E` = 40519, `F6 2C` = 11510),
and because the same low byte means different commands under different high
bytes (`0x1F46` moves to the grinder, `0x9E46` starts a brew). Never match a
command on its low byte alone.

The first payload byte of most commands is `0x01`. It is part of the payload,
not a separate marker. [A command-frame.md]

[A README.md] calls the header 12 bytes in one place. It is 9.

### Checksum

CRC-16/KERMIT: polynomial `0x1021` processed reflected (`0x8408`), initial
value 0, no final XOR, over every byte before the checksum, stored
little-endian. The check value for the ASCII text `123456789` is `0x2189`.
[B protocol.py], [A command-frame.md]

[A README.md] notes that PyBloom's prose describes a different variant (initial
`0xFFFF` with a final XOR) that does not match PyBloom's own code.

## Notifications

[B telemetry.py], [A notification-frame.md]

A notification is a frame with bytes `58 02 07`. The command code says what it
is about. The payload normally starts with a marker byte `0xC1`, and the data
follows it (so data starts at offset 10).

| Code | Seen as | Meaning | Data after the marker |
|------|---------|---------|-----------------------|
| same as a command written | `a6 1f`, `41 1f`, `42 1f`, ... | acknowledgement of that command | usually none; the status handshake's has 16 bytes, below |
| `0x1F57` (8023) | `57 1f` | machine state | state byte, then `00 00 00` |
| `0x9E4B` (40523) | `4b 9e` | water weight | float32, **milligrams** |
| `0x5015` (20501) | `15 50` | cup (coffee) weight | float32, grams |
| `0x9E49` (40521) | `49 9e` [M] | machine information | see below |
| `0x2CF6` (11510) | `f6 2c` | a preset slot was received | marker is `0xC2`, not `0xC1` |
| `0x1F49` (8009) | `49 1f` | fell asleep: see [Left alone](#left-alone) [M] | none |
| `0x1F4B` (8011) | `4b 1f` | awake again, right after a session start [M] | none |

Points where the sources differ or are thin:

- [B] and [A] read offset 3 alone as the "type" and offset 4 as a sub-type.
  [A notification-frame.md] says offset 4 is always `0x07`; the captured frames
  show `1f`, `9e` and `50` there. It is the high byte of the command code.
- [A notification-frame.md] also describes machine responses with the header
  `58 01 01`, carrying the codes under "Response codes". The captured traffic
  quoted by [B] is all `58 02 07`. [A]'s example programs accept both.
- [A]'s example notification bytes (13-byte length, `00 00` checksums) are
  illustrative and do not add up. Do not test against them.
- [A notification-frame.md] says several notifications can arrive joined in one
  Bluetooth packet; split them using the length field.
- Ignore anything shorter than 11 bytes or not starting with `0x58`. The 11-byte
  minimum is this project's own (the length of a frame with no payload); the
  references say 10.
- The weight frames stream about ten times a second, idle or not. An untared
  scale reads nonsense; [B telemetry.py] drops NaN and anything outside 0 to
  2000 g. [A scale-telemetry.md]
- Frames with low byte `0x39` to `0x40` carry brew progress that nobody has
  decoded; [B ROADMAP.md] thinks `0x3E` counts pours.

Captured examples ([B tests/test_telemetry.py], [B tests/test_client.py]):

```
580207571f10000000c11f000000ce5e    state: armed (0x1F)
580207571f10000000c1010000002d33    state: idle (0x01)
580207571f10000000c11e0000007542    state: awaiting confirm (0x1E)
580207a61f0c000000c12b8f            acknowledgement of 0x1FA6
580207411f0c000000c1ab6a            acknowledgement of 0x1F41
5802074b9e10000000c100000000fd32    water weight 0.0
580207155010000000c19eef4141ceba    cup weight 12.12 g
```

The acknowledgement of a preset slot, computed (the source gives the start and
the last bytes `c2 d204`, and the checksum of this frame comes out as `d204`):

```
580207f62c0c000000c2d204
```

### Status handshake acknowledgement

The machine acknowledges `0x1F56` with 16 data bytes. In every one seen, they
are 13 zero bytes, `10`, `00`, and then a last byte that matched the machine
state at the time: `0x41`, `0x1D` or `0x1F`. That the last byte *is* the state is
our inference from those three values. In at least two of our runs no
acknowledgement arrived: [captures/status.log](captures/status.log), and the run
that tried code 11501. [M; the second log is unpublished, as is the one with the
`0x1D` acknowledgement]

This project takes the state from that byte until the machine reports one
(`0x1F57`) on the same connection, because a machine left armed reports none by
itself. A state report always wins. An acknowledgement of any other length, or
with a last byte of 0, is not read this way.

```
580207561f1c000000c1000000000000000000000000001000410373    at rest in Auto mode, captured [M]
580207561f1c000000c10000000000000000000000000010001deaeb    during the brief 0x1D, captured [M, unpublished log]
580207561f1c000000c10000000000000000000000000010001ff8c8    with a recipe armed, captured [M]
```

### Machine information

The data of `0x9E49`, offsets from the first byte after the marker. The machine
sends it unasked shortly after the session starts; it can arrive before the
`0x1F56` handshake is written. [M] ([captures/load-example.log](captures/load-example.log)
shows when, with the data hidden.) ([A machine-info.md] says it follows the
handshake.)

What our machine sent is 63 data bytes [M, unpublished log: everything this
section says about the contents rests on it]:

| Offset | Size | What was there |
|--------|------|----------------|
| 0 | 13 | serial number, text (**never log or commit it**) |
| 13 | 6 | `ff ff ff ff ff ff`, where [A] puts a model name |
| 19 | 10 | firmware version, text: `V12.0D.500` |
| 29 | 34 | binary, see below |

The 34 bytes from offset 29 are not decoded. They are deliberately not published,
because they may identify the machine. The one value given here is at offsets 51
to 54: `91 32 78 56`, which command 11511 takes for Auto mode, and the machine was
in Auto mode. We infer that the frame reports the mode; it has not been seen in
Pro mode.

The layout the sources give, from [A machine-info.md], with 34 bytes as its
minimum length. We have not seen it, and its fields after the firmware do not
obviously fit what we did see:

| Offset | Size | Field |
|--------|------|-------|
| 0 | 13 | serial number, text, NUL padded |
| 13 | 6 | model, text |
| 19 | 10 | firmware version, text |
| 33 | 1 | water level, 1 = ok |
| 34 | 1 | system status |
| 36 | 1 | water volume |

When redacting, treat any notification whose first code byte is `0x49` as machine
information, and hide the data of one that fits neither shape. In one that does,
hide the serial number, the checksum, and every byte from offset 29 whose meaning
is not known.

### Response codes

From PyBloom via [A notification-frame.md]. They are command codes in the same
16-bit space; which of them `V12.0D.500` really sends is unverified, apart from
8023, 20501, 40521 and 40523, which we saw [M].

| Codes | Meaning |
|-------|---------|
| 9000, 9004 | dripper arrived at / left the grinder position |
| 9001, 9006 | arrived at / left the brewer position |
| 9002, 9008 | arrived at / left the scale position |
| 9003, 40507 | grinding began / finished |
| 9005, 40511 | pouring began / finished |
| 9009, 9010 | grinder / brewer paused |
| 8015, 8023 | unit changed, machine activity |
| 8105, 8106, 8107, 8108 | grind size, grind speed, brewer mode, water temperature (u32, tenths of °C) |
| 8203, 8204 | dripper position error, invalid dose or water |
| 10507, 20501 | current weight |
| 4508, 40523 | water source, water volume |
| 40501, 40502, 40505 | pod state, coffee recipe started, dripper position |
| 40510, 40512, 40513 | blooming, recipe complete, recipe complete (variant) |
| 40517 | ground empty: no beans |
| 40521 | machine information |
| 40522 | out of water |

## Machine states

The first data byte of a `0x1F57` notification. [B telemetry.py],
[A machine-states.md]

| State | Meaning |
|-------|---------|
| `0x01` | idle; also after a brew, once the cup is lifted |
| `0x0A` | at rest, five minutes after the last state: see [Left alone](#left-alone) [M] |
| `0x0C` | refused: no water |
| `0x0F` | refused: no beans; the machine waits |
| `0x10` | brewing (pouring) |
| `0x1D` | receiving a recipe |
| `0x1E` | committed, awaiting confirmation (about 99 s countdown) |
| `0x1F` | armed: recipe loaded, waiting for approval |
| `0x22` | starting: grinding, spinning up. In [the brew we recorded](#a-whole-brew) also all of the pouring [M] |
| `0x23` | brewing, mid-pour |
| `0x24` | coffee ready (the beep), cup still on the scale |
| `0x25` | presets saved |
| `0x3B` | brewing |
| `0x41` | brew complete, **and also** the Auto mode preset selector |
| `0x42` | not known; seen once at rest in Auto mode, a minute before a recipe was loaded [M] |
| `0x43` | saving presets; [B docs/REVERSE-ENGINEERING.md] instead calls it a brew record with live weights (the sources conflict) |

- Normal brew: `01` → `1D` → `1F` → `1E` → `22` → `10`/`23`/`3B` → `24` → `01`.
- Which code means brewing, and whether a brew ends on `0x24` or `0x41`,
  differs between app captures and hardware runs. Treat all of them as such.
- After `0x22` the machine can grind for about 20 s without sending any state.
  That is not a stall.
- Resting in Auto mode, the machine reports `0x1D` and about a second later
  `0x41`, shortly after a connection is made. In every capture these came after
  the `0x1F56` handshake had been written, so they may be its answer; we have not
  seen whether the machine sends them without one.
  [captures/status.log](captures/status.log) shows `0x41` with no `0x1D`. That
  `0x1D` is not a recipe being loaded. [M]
- Connecting to a machine that had been left armed brought no state
  notification in the few seconds before we cancelled. [M]

### A whole brew

One brew of 17 g and 272 ml in four pours, started from our page in Auto mode, on
`V12.0D.500` [M]. The machine was watched from the Pi that holds the link; the
water is its own reading (20501 and 40523).

| Time | State | What happened |
|------|-------|---------------|
| 0:00 | `0x1F` | armed |
| 0:01 | `0x1E` | committed |
| 0:03 | `0x22` | started; grinding, then all four pours |
| 4:09 | `0x24` | coffee ready |
| 4:30 | `0x41` | the cup was lifted |
| 9:29 | `0x0A` | at rest, five minutes later |

- **Neither `0x10`, `0x23` nor `0x3B` came.** From start to finish the state was
  `0x22`, so on this firmware it says "brewing", not "about to".
- In Auto mode the brew ended in `0x41`, not `0x01`.
- The water stood still at 45, 122, 197 and 272 g: exactly the pours of 45, 77,
  75 and 75 ml.
- The pauses were 37, 15 and 14 s, where the recipe has 30, 15 and 15. The first
  may be longer because the dripper is shaken after that pour; we did not check.
- `0x24` came 57 s after the last water. The cup then held about 232 g.
- The link held throughout. The longest time without any notification was 11 s.

### Left alone

Measured twice with the link held and nobody at the machine, which rested in Auto
mode [M] ([captures/pi-hold.log](captures/pi-hold.log),
[captures/pi-wake.log](captures/pi-wake.log)):

| After | What the machine does |
|-------|-----------------------|
| 5 min | reports state `0x0A` |
| 10 min | sends `0x1F49`; no more water weight comes, and the cup weight stays at exactly 50.0 g, which is not a reading |

```
580207571f10000000c10a00000038f3    state 0x0A, captured
580207491f0c000000c147b4            0x1F49, captured
5802074b1f0c000000c1fc83            0x1F4B, captured
```

- That `0x1F49` means asleep and `0x1F4B` awake is our reading of this. We did not
  look at the screen.
- A held connection does not keep the machine awake, and sleep does not end the
  connection: it lasted an hour with no drop.
- Session start and the status handshake wake it. `0x41` came within a second and a half,
  from `0x0A` and from sleep, and after sleep `0x1F4B` came first. The weights were
  real again, and the five and ten minutes started over. A new connection with the
  same two commands also woke it.
- During sleep it sent five bursts of about 6 kB within an hour, at irregular
  times. The first packet of each starts like a frame, with command and length 0,
  and then holds zeros. We did not record the rest. They are not frames.

## Commands

Payloads of `01` are a single byte. "Verified" means [B] reports using it on
hardware or quotes it from a capture; the rest are PyBloom's, relayed by [A],
and untested.

### Used by this project

| Code | Decimal | Type | Meaning | Payload |
|------|---------|------|---------|---------|
| `0x1FA4` | 8100 | 01 | session start; the machine shows "connected" | `01 b9 00 00 00 01 00 00 00` |
| `0x1F56` | 8022 | 01 | status handshake | `01` |
| `0x1FA6` | 8102 | 01 | dose (and bypass water) | 13 bytes, below |
| `0x1FA8` | 8104 | 01 | two float32: see below | 9 bytes |
| `0x1F41` | 8001 | 01 | recipe, grinder on | recipe payload |
| `0x1F44` | 8004 | 01 | recipe, grinder off | recipe payload |
| `0x1F42` | 8002 | 01 | **commit a brew** | `01` |
| `0x9E46` | 40518 | 01 | **start a brew** | `01` |
| `0x9E47` | 40519 | 01 | cancel a brew | `01` |
| `0x2CF6` | 11510 | 02 | write one dial preset | below |
| `0x2CF7` | 11511 | 02 | switch Pro / Auto mode | below |

Sources: [B protocol.py], [A load-sequence.md], [A brew-control.md],
[A easy-mode-slots.md].

**`0x1FA6` payload** is `01`, then three u32: bypass water volume (float32
bits), bypass temperature × 10 (float32 bits), dose in grams. So the dose is the
byte at payload offset 9, and with no bypass everything else is zero.
[B protocol.py], [A recipe-setup.md]

**`0x1FA8` payload** is `01`, float32, float32. **The sources disagree on what
it means.** [B] and [A load-sequence.md] call the values preheat ("stage")
temperatures, default 110.0 and 90.0, range 40 to 130 °C. PyBloom, via
[A recipe-setup.md], calls the same command "set cup" with maximum and minimum
cup weight: pod 80/40, dripper 90/40, other 90/40, and minimum 0 to skip cup
detection with ground coffee. [B]'s 110/90 is what its capture and working loads
use, so send that until measured otherwise, and do not present it to a user as a
temperature.

### Known but not used

| Codes (decimal) | Meaning | Payload |
|-----------------|---------|---------|
| 3500, 3505 | grinder start, stop | `01` |
| 8006 | move to grinder | u32 size, u32 speed |
| 8012, 8018, 8020 | grinder quit, pause, restart | none given |
| 4506, 4507 | manual pour start, stop | start: float32 flow×10, float32 volume×10, float32 temp×10, u32 water source, u32 pattern |
| 8013, 8019, 8021 | brewer quit, pause, restart | none given |
| 4510 | set water temperature | u32 °C × 10 |
| 8016 | set pour pattern | u32: 0 center, 1 circular, 2 spiral |
| 8017 | start a brew and quit | none given |
| 2500 to 2505 | dripper left, right, vibrate, left one step, right one step, stop | `01` |
| 40516 | advance a recipe step (Easy mode) | none given |
| 4512, 4513 | make tea, send tea recipe | not documented |

[A README.md], [A brew-control.md], [A grinder-control.md],
[A dripper-scale.md].

## Loading a recipe

[B client.py], [A load-sequence.md]. Loading arms the machine and never starts a
brew.

| Step | Frame | Then wait |
|------|-------|-----------|
| 1 | `0x1FA4` session start | 0.5 s |
| 2 | `0x1F56` handshake | about 2 s; a fresh connection will not arm if rushed |
| 3 | `0x1FA6` dose | 0.4 s |
| 4 | `0x1FA8` | 0.4 s |
| 5 | `0x1F41` or `0x1F44` recipe | until state `0x1F` (armed); [B] allows 10 s |

[B] paces the writes with these delays and does not wait for each
acknowledgement.

Measured with the example below [M]: it was accepted from Auto mode and armed
less than 2 s after the dose frame was written, and each load frame was
acknowledged in about 0.4 s. The armed recipe was still there after
disconnecting and connecting again.

**Mode.** [A]'s command line tool description says it switches to Pro mode
before loading because Auto mode rejects writes with state `0x41`. Its code, and
[B]'s loading code, send no mode switch. None is needed: a load sent in Auto
mode (state `0x41`) goes to armed (`0x1F`) without one. [M]

### Example recipe

Dose 15 g, grind 60, four spiral pours, 240 ml, ratio 1:16. These are the pours
of the captured preset writes further down; the dose is ours.

| Pour | ml | °C | Pattern | Agitate | Pause s | rpm | Flow ml/s |
|------|----|----|---------|---------|---------|-----|-----------|
| 1 | 50 | 92 | spiral | yes | 45 | 120 | 3.0 |
| 2 | 70 | 91 | spiral | no | 5 | (120) | 3.0 |
| 3 | 65 | 90 | spiral | no | 5 | (120) | 3.0 |
| 4 | 55 | 90 | spiral | no | 5 | (120) | 3.0 |

The load sequence for it, all **computed**; the machine accepted these bytes
[M] ([captures/load-example.log](captures/load-example.log)):

```
580101a41f1400000001b900000001000000bdd1
580101561f0c00000001c015
580101a61f180000000100000000000000000f00000050fd
580101a81f14000000010000dc420000b44221a1
580101411f2f0000000120325c0202d300781e465b0200fb00001e415a0200fb00001e375a0200fb00001e3ca091da
```

## Recipe payload

[B protocol.py], [A recipe-payload.md]

```
01 | body length (u8) | pour segments | grind (u8) | ratio (u8)
```

One pour is 8 bytes:

| Offset | Value |
|--------|-------|
| 0 | volume, ml |
| 1 | temperature, °C |
| 2 | pattern |
| 3 | agitation |
| 4 | pause after the pour, as `(256 - seconds) & 0xFF` |
| 5 | `0x00` |
| 6 | rpm, **first pour only**; `0x00` on the rest |
| 7 | flow, ml/s × 10 |

| Pattern | Agitate | byte 2 | byte 3 |
|---------|---------|--------|--------|
| spiral | yes | `02` | `02` |
| spiral | no | `02` | `00` |
| ring | no | `01` | `00` |
| center | no | `00` | `00` |

[B protocol.py] says that only some of these combinations were verified in its
capture and the rest are extrapolated, without saying which. It gives `00 01`
for center; the app sends `00 00` [I], and so do we. In the app's writes byte 3
took the values 0 to 3 with spiral, 0 with ring and 0 with center [I]. It is two
bits: 1 to agitate before the pour and 2 after it. A recipe whose share link has
agitation before its first pour only was written with 1 there [I] [X].

**Over 127 ml.** For each full 127 ml while more than 127 remains, emit a 4-byte
segment `[127, temp, pattern, agitation]`, then one 8-byte segment with the
remainder.

**Grind.** 1 to 80. No grind (ground coffee) is byte `0xFE` **and** command
`0x1F44`. A literal 0 would grind at the finest setting.

**Ratio byte.** `round(total pour ml / dose g × 10)`. **The machine accepts a
load only if this byte matches the water and dose.** Because it is one byte, the
ratio cannot exceed 1:25.5. At an exact half, [B] (Python) rounds to even and
[A]'s Swift rounds up; which the machine accepts is unknown.

The body length is one byte, so the segments cannot exceed 255 bytes.

**Bypass water**, water added past the coffee, is one more segment after the
pours in a preset the app wrote [I]: volume, temperature, and zero for all the
rest, so also for the flow. The recipe has one pour of 55 ml and 5 ml of bypass
water, both at 85 °C, for 11 g of ground coffee, and its share link says the same
[X]:

```
37 55 02 00 fb 00 78 23    55 ml, 85 °C, spiral, pause 5 s, 120 rpm, 3.5 ml/s
05 55 00 00 00 00 00 00    5 ml, 85 °C of bypass water
fe 32                      no grind, ratio 5.0
```

The ratio leaves the bypass water out: 55 / 11 is 5.0. The machine took this
preset four times. More than 127 ml has not been seen, so we allow no more.

To **brew** such a recipe, [B] and [A] put bypass water into the dose command
`0x1FA6`. We have never seen that with a value, and don't know whether the recipe
payload then has the segment as well. Nor has a load with a single pour been
tried. Our program sends neither: it writes such recipes to the dials only.

**Older format.** PyBloom describes a second layout
(`length | 4-byte steps | 4-byte per-pour data | grind, water × 10`), documented
in [A recipe-payload.md]. We do not use it; [B] verified the layout above.

The worked example in [A recipe-payload.md] has ratio byte `0x64` for 100 ml at
15 g, which contradicts the formula (it gives `0x43`, and the note under the
example says `0x45`).

## Limits

The strictest ranges, from [B recipe.py] and [B README.md], which attributes most
to xBloom's published specifications.

| Field | Range | Disagreement |
|-------|-------|--------------|
| dose | 1 to 18 g (the app's maximum) | [A]'s Swift tool allows 1 to 25; PyBloom 4 to 25; pods are fixed at 15 |
| grind | 1 to 80, or no grind | [A grinder-control.md] mentions some recipes up to 150 |
| pours | at least 1 | [B] asks for 2, a bloom and a first pour; [A]'s Swift tool allows 1, and so does the app [I] |
| bypass water | 1 to 127 ml, 40 to 95 °C | our own: see [Recipe payload](#recipe-payload) |
| pour volume | 1 to 4000 ml | the upper bound is only a sanity guard |
| temperature | 40 to 95 °C, whole degrees | the app also has "RT" and "BP" settings, whose bytes are unknown |
| pattern | spiral, ring, center; agitation with spiral only | |
| pause | 0 to 255 s | the machine's countdown stops near 99 |
| rpm | 60 to 120 in steps of 10; 0 allowed for center | [A]'s Swift tool also allows 0 with other patterns; [B] does not check the steps |
| flow | 3.0 to 3.5 ml/s in steps of 0.1 | [B]'s own byte-comparison tests use 2.8 |
| ratio | total water / dose, at most 25.5 | |

## Brewing

A brew is **two frames**: commit, then, only if needed, start. [B client.py],
[B protocol.py], [A brew-control.md]

```
580101421f0c000000017fcf    commit 0x1F42, captured
580101469e0c0000000180a1    start  0x9E46, captured
580101479e0c00000001553e    cancel 0x9E47, captured
```

> **Commit alone can start the water.** Some machines go from commit straight to
> grinding and pouring, and [B docs/REVERSE-ENGINEERING.md] says commit starts
> the brew past the machine's own prompt. Treat commit as the dangerous step.
>
> **Start sent into a running brew aborts it** back to armed.

[B]'s procedure: with the machine armed (`0x1F`), send commit and watch for up to
8 s. If the state reaches `0x22` or `0x3B`, the brew is running: do not send
start. If it shows `0x0C` or `0x0F`, it refused: do not send start. Only if it
sits in `0x1E` send start.

[B client.py]'s code is looser than its own description: it sends start whenever
none of `0x22`, `0x3B`, `0x0C` or `0x0F` arrives within 8 s. That list also
leaves out `0x10` and `0x23`, which are brewing.

**This project's rule:** send start only if the last state seen is `0x1E`. On
`0x10`, `0x23`, `0x24` or silence, do not send it.

Cancel aborts a committed or running brew. Sent while the machine is armed, it is
acknowledged and takes the machine back to its resting state, `0x41` in Auto
mode. [M]

```
580207479e0c000000c1ef33    acknowledgement of cancel, captured [M]
```

## Dial presets

Three presets, A, B and C, brewed from the machine's dial. [B protocol.py],
[B client.py], [A easy-mode-slots.md]

On the machine there are three separate dials, one for each preset. Turning each
one click both ways sent nothing over Bluetooth and, its owner saw, changed
nothing on the screen [M]. Pressing the middle dial three times switches between
Auto and Pro mode
([The Basic Barista's set-up guide](https://thebasicbarista.com/blogs/article/how-to-set-up-the-xbloom-studio-guide);
not tried by us).

`0x2CF6` payload, type `0x02`:

```
01 | slot (0=A, 1=B, 2=C) | flags | recipe payload without its leading 01
```

Flags: `0x12` scale on, `0x02` scale off. No grind is grind byte `0xFE` here too.
The dose is not sent; only the ratio byte.

- **Always write all three.** The machine stores them together. One or two
  leaves it stuck at state `0x43` showing RETRY. There is no commit frame.
- **Pro mode only,** says [B protocol.py]: in Auto mode (`0x41`) writes are
  rejected. The app does it differently, see below.

Sequence: session start; switch to Pro; wait for state `0x01`; wait 1 s; write
A, B, C 0.5 s apart; wait for state `0x25` (by way of `0x43`), then `0x01`;
switch to Auto. A notification with low byte `0xF8` announces the save.

Mode switch `0x2CF7`, type `0x02`, payload `01` then four bytes:

```
580102f72c1000000001000000002a90    Pro  (00 00 00 00), captured
580102f72c100000000191327856ff58    Auto (91 32 78 56), captured
```

**What the app does** [I], in all four writes recorded, each for a change to one
dial:

- It sends all three slots, from Auto mode (`0x41`), with no session start and no
  mode switch before them.
- It sends the next slot as soon as the one before is acknowledged (`0x2CF6`,
  marker `0xC2`), which takes about 0.5 s.
- The machine then reports `0x43`, sends `0x2CF8` (marker `0xC2`), reports `0x25`,
  and is back at `0x41` about 4.5 s after the last slot was sent.
- Two slots had flags `0x12`. The third, a recipe without grinding, had `0x15`.
  In the app the first two recipes use the Omni dripper and the third the cup
  type "Other", so the low half is most likely the cup type: 2 Omni, 5 other.
  We send `0x12` or `0x15`, by the recipe's cup.

Our program still switches to Pro mode as [B] describes. Neither way has been
tried from it on a real machine. The frames are the same; around them:

| | App [I] | Our program, after [B] |
|---|---|---|
| before | nothing | session start, Pro mode, wait for `0x01`, 1 s |
| between slots | waits for each acknowledgement | 0.5 s |
| done | `0x43`, `0x25`, back at `0x41` | `0x43`, `0x25`, `0x01` |
| after | nothing | Auto mode |

The app's way is the one seen to work on this machine and firmware (V12.0D.500),
and it cannot leave the machine in Pro mode.

PyBloom also has an 11511 form with a one-byte payload, `01` for easy and `02`
for pro ([A easy-mode-slots.md]). Unverified.

Captured preset writes ([B tests/test_save_slot.py]), slot A with the scale on
and slot C with it off, ratio 1:16:

```
580102f62c3100000001001220325c0202d300781e465b0200fb00001e415a0200fb00001e375a0200fb00001e3ca00838
580102f62c3100000001020220325c0202d300781e465b0200fb00001e415a0200fb00001e375a0200fb00001e3ca0fdd0
```

## Reading the dial

**No source knows how to read the presets back.** [B README.md] states that the
machine offers no way to do it and that the official app does not read them
either; it sends its own copy again. [A] says nothing about reading them. Neither
claim is proof that no command exists.

**The app does not read them** [I]. On connecting it sent the session start and
nothing else, and opening its screen for the three dials sent nothing. It shows
what it knows itself.

Command codes near the preset commands:

| Code | Decimal | What is known |
|------|---------|---------------|
| `0x2CF6` | 11510 | write a preset |
| `0x2CF7` | 11511 | switch mode |
| `0x2CF8` | 11512 | a notification when presets are saved [I]; the sources give only the low byte |

No other code in the 11500 range appears in either source.

### What we tried [M]

The logs for 11500, 11506, 11508 and 11513 are in [captures/](captures/), with
reply data hidden. The reply data below, and that the other codes did nothing,
rest on unpublished logs. [M, unpublished log]

Every code from 11500 to 11520 except 11510 (writes a preset) and 11511
(switches mode) was sent once, as type `0x02` with payload `01`, with the machine
resting in Auto mode and empty. The state never changed.

| Codes | Result |
|-------|--------|
| 11500, 11501, 11502, 11503, 11504, 11505, 11507, 11509, 11512, 11514, 11515, 11516, 11517, 11518, 11519, 11520 | nothing |
| 11506 (`0x2CF2`) | acknowledged, marker `0xC2`, data `70 03 00 00` (880 as a u32) |
| 11508 (`0x2CF4`) | acknowledged, marker `0xC2`, data `e8 03 00 00` (1000 as a u32) |
| 11513 (`0x2CF9`) | not acknowledged; 0.45 s later one frame arrived with code `0x2D5D` (11613), 12 bytes long, whose checksum did not match. Its data byte was not recorded |

```
580207f22c10000000c270030000a0f6    reply to 11506, captured [M, unpublished log]
580207f42c10000000c2e8030000c008    reply to 11508, captured [M, unpublished log]
```

What 880 and 1000 mean is unknown. Four bytes cannot hold a recipe. **We know of
no way to read the presets**, and the app uses none. That is not proof: other
payloads, the command type `0x01`, codes outside this range and Pro mode were
not tried.

### Other leads

The information dump `0x9E49` is not one: it was the same, byte for byte, with
another recipe on dial B and with the first one back [I].

None of these is known to carry preset data:

- notifications the machine might send when a preset is selected by pressing its
  dial (turning the dials sent nothing);
- the decimal-code readouts above (8105 to 8108) report current settings, not
  stored presets;
- the xBloom cloud account lists recipes, not what is on the dial
  ([B cloud.py]).

Do not send a code whose effect is unknown while water or beans are loaded.

## Share links

Unofficial web API; [A] does not cover it. First learned from [B cloud.py], then
checked on 2026-12-26 against one public recipe that xBloom itself publishes,
and against the script of the page its link opens. **[X] in this section marks
what was seen then, from xBloom's servers: its reply, its page and the page's
script.** It is not [M]: nothing here was tried on our machine.

A link is `https://share-h5.xbloom.com/?id=<share id>` [X]. The one seen had a
24-character id, Base64 with its `=` padding URL-encoded. No other host was
seen, and we have not seen the text the app puts around a link. The page reads
`id` from the query and sends it on [X]:

```
POST https://client-api.xbloom.com/RecipeDetail.html
Content-Type: application/json; charset=utf-8
Referer: https://share-h5.xbloom.com/

{"tableIdOfRSA": "<share id>", "interfaceVersion": 19700101, "skey": "testskey"}
```

No sign-in and no encryption; `skey` is a fixed value in the page's script [X].
Whether the `Referer` is needed was not tried. The reply was status 200, 1.4 kB
of JSON, with `"result": "success"` and the recipe under `recipeVo` [X]. [B] says
that otherwise `info` holds a message; we have not seen a refusal.

| Field | Meaning |
|-------|---------|
| `theName` | name [X] |
| `dose` | grams, a float [X] |
| `grandWater` | the **ratio**, not the water volume: 16 with a 15 g dose and 240 ml of pours [X] |
| `grinderSize` | grind, a float [X]; [B] says it is absent when the grinder is off |
| `isSetGrinderSize` | 1 on; the page shows "OFF" for anything else [X]. All booleans are 1 = yes, 2 = no |
| `rpm` | one value for the recipe [X] |
| `pourList` | the pours, an ordinary list [X] |
| `pourDataJSONStr` | [B]'s first choice, the pours as JSON inside a string. **Not in the reply we saw** [X]; still read if `pourList` is missing |
| pour `volume`, `temperature`, `flowRate`, `pausing` | ml, °C, ml/s, seconds [X]. The page shows a temperature above 95 as "BP" and below 40 as "RT" [X] |
| pour `pattern` | 1 center, 2 spiral, 3 ring: **inferred** from the pictures the page draws for them [X], never checked by brewing. [B] says app-made recipes store both spiral and ring as 2; the reply we saw used 2 and 3. The import takes 2 as spiral and says in the notes to check |
| pour `isEnableVibrationBefore`, `isEnableVibrationAfter` | agitation before and after the pour [X] |
| `isEnableBypassWater`, `bypassVolume`, `bypassTemp` | water added past the coffee; the last two have values even when it is off (2) [X] |
| `cupType` | 1 xPod, 2 Omni, 4 Omni Brewer for tea, otherwise "Other" [X] |

The reply also holds `shareRecipeLink`, ids, a colour and a picture address
(`shareMemberHead`) [X]. [internal/share/testdata](../internal/share/testdata)
has its shape with made-up values.

What the import does where our recipe cannot say the same thing: bypass water
outside our limits is left out; a tea recipe is refused. An xPod recipe, and any cup
type not in the table, becomes one for another cup. Bypass water that is left out
and an xPod are written in the recipe's notes.

## Unknown

- Whether anything can read the dial presets (above).
- The preset flags for an xPod and for tea, and what changes if a recipe for
  another cup is written with `0x12`.
- What the replies to 11506 and 11508, the `0x2D5D` frame and the
  binary part of the machine information mean.
- The meaning of `0x1FA8`.
- What the bursts of data during sleep hold, and whether a sleeping machine takes a
  recipe without being woken first.
- Anything in Pro mode.
- What `ffe3` carries, and the brew progress notifications.
- The bytes for the "RT" and "BP" temperatures.
- Behaviour on any firmware other than `V12.0D.500`.
- The acknowledgement of start.
- The longest write a host other than a Mac allows, and how the machine treats a
  frame split over more than one write.
