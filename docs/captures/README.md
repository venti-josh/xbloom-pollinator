# Captures

Output of `cmd/probe` against one xBloom Studio, firmware `V12.0D.500`, from a
macOS host on 2026-12-26 (times are UTC, so the next day). What they show is
written up in [../protocol.md](../protocol.md) under the label [M]. The machine
rested in Auto mode, and was empty of water and beans for `try-read`.

`tx` is what the probe wrote, `rx` what the machine sent. Weight readings are
printed every time or summarised every 10 s.

| File | Command and what was done |
|------|---------------------------|
| [status.log](status.log) | `probe status` |
| [load-example.log](load-example.log) | `probe load-example`: arms the machine, starts nothing |
| [cancel.log](cancel.log) | `probe cancel`, on the machine that `load-example` had left armed |
| [dial-turns.log](dial-turns.log) | `probe hold --for 150s` while the owner turned each of the three dials a click both ways: nothing was sent for it |
| [try-read-11500.log](try-read-11500.log) | `probe try-read --code 11500`: no reply, like most codes |
| [try-read-11506.log](try-read-11506.log) | code 11506: acknowledged with 4 data bytes |
| [try-read-11508.log](try-read-11508.log) | code 11508: acknowledged with 4 data bytes |
| [try-read-11513.log](try-read-11513.log) | code 11513: one unreadable frame followed |

These logs were made before the probe could read this firmware's machine
information frame, so it hid that frame and, in `try-read`, the data of replies.
The two reply frames are quoted in [../protocol.md](../protocol.md). Hidden
parts show as `[N bytes hidden]`. No capture here holds the machine's serial
number or Bluetooth address.

## What is not here

Some statements marked [M] in [../protocol.md](../protocol.md) rest on logs that
are not published. It marks them "unpublished log":

- the status handshake acknowledgement seen during the brief `0x1D` state, and
  that the run trying code 11501 got no acknowledgement;
- the contents of the machine information frame;
- the data of the replies to 11506 and 11508;
- the name the machine advertised;
- how long connecting and subscribing take;
- that the other codes tried did nothing (all but 11500, 11506, 11508 and 11513).
