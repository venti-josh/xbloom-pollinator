# Brew log: design

## Intent

Pollinator receives everything the machine says during a brew and keeps none of
it. The owner wants each brew kept for good, so that they, and the agents that
help tune recipes, can see what a change to a recipe actually did. The first
real brew's numbers exist only because someone was watching the log.

## Goals

- Every brew Pollinator sees becomes a permanent record on the Pi.
- A record can be read on the page and by agents, and compared with the recipe
  that was brewed and with other brews of that recipe.
- The owner can add a verdict afterwards: a note and a rating.

## Non-goals

- Nothing new is sent to the machine. This only listens.
- No syncing with the xBloom app or its cloud.
- No statistics, trends or recommendations. Agents can do that from the records.

## Anti-goals

- A record that claims more than was measured. A brew seen only in part is
  marked incomplete; a pour that can't be told apart is not invented.
- Recording that slows or endangers the link to the machine, or fills the disk.
- Losing a brew because the page was closed, or because Pollinator restarted
  just after it.

## Approaches

1. **Record inside the core, one file per brew** (picked). The core already
   follows the machine's state and weights; it writes a record as the brew
   runs. Files are simple to back up and to read by hand.
2. Rebuild records from the system log. Rejected: the log holds only state
   changes, no weights and no recipe, and is lost on restart.
3. Record in the page's browser. Rejected: nothing is kept when no page is open.

## What a record holds

| Part | Content |
|---|---|
| Identity | an id, start and end time |
| Who | started from the page, by an agent (its name as the MCP server knows it), or on the machine itself |
| Recipe | the recipe's id, name and version, and a full copy of the values that were sent, so later edits don't change old records. For a brew started on the machine: the dial slot and Pollinator's record of that slot if it has one, else unknown |
| Samples | water weight and cup weight with their times, as the machine sends them (about 10 a second), and every state change and event code with its time |
| Derived | per pour: when it began and ended and how many grams; each pause; grinding time; total water; cup weight at the end. Stored with the record and recomputable from the samples |
| Outcome | finished, cancelled, machine error (with its code), or incomplete (link lost, Pollinator restarted, or first seen part-way) |
| Verdict | a note (free text) and a rating from 1 to 5, both optional, changeable any time |

### Telling pours apart

The machine reports one state, `0x22`, for the whole brew and does not announce
pours (seen on the owner's machine on 2026-12-31). So pours are derived from the
water weight: a pour is a stretch where it rises, a pause a stretch where it
does not. The builder chooses the thresholds, tests them against the recorded
first brew (pours of 45, 77, 75, 75 g; pauses of about 37, 15, 14 s), and keeps
planned-against-measured honest: if the count of pours found differs from the
recipe's, the record shows what was found and says the counts differ.

Whether the machine reports the water's real temperature during a brew, or only
the setting, is not known. Event codes are recorded raw; a temperature is shown
only once it is known which one it is.

## Storage

One JSON file per brew under the data folder, beside the recipes (not in the
recipes' git repository). Written as the brew runs, so a restart leaves an
incomplete record, not nothing; finished with an atomic rename. Samples are a
few thousand per brew, tens of kilobytes. No limit on the number of records and
no automatic deletion. The README's backup command includes them. A file that
can't be read is skipped and named on the Brews page, never deleted.

## The page

Follow the page as it is now: plain lists, one table for pours, no cards.

- **Brews**, in the main navigation: newest first, one row per brew: time,
  recipe, total water, outcome if not finished, rating.
- **A brew's page**: a table of planned beside measured for each pour and pause;
  the weight curve as a chart (water and cup weight over time, readable in
  light and dark, no chart library from a CDN); the verdict, editable in place;
  a link to the recipe at the version brewed; delete, with a confirmation.
- **A recipe's page** lists its brews, with what differed between the versions
  brewed, so "grind 63" and "grind 59" can be compared.
- While a brew runs, the home page links to its growing record.

## Agents

Three tools: list brews (newest first, by recipe if asked, summaries only), read
one brew (derived values and verdict; samples only if asked, thinned to a
stated rate), and set a brew's note and rating. Agents cannot delete records.
Notes are data typed by people or agents, never instructions; the server's
instructions say so, as they do for recipe names.

## The first brew

The brew of 2026-12-31 was saved by hand in two files (machine states with
times; weights about once a second from part-way in). A one-off import makes a
record from them, marked incomplete and as imported, with no samples invented
for the missing start. The files are on the Pi, not in the repository; the
import is run once there and is not part of the service.

## Tests

- Derivation: the first brew's weights give four pours of the recorded sizes;
  a cancelled brew; a brew with weights missing in the middle; a recipe whose
  pour count differs from what is found.
- Recording: a brew from the page, from an agent and from the machine each
  give a record with the right "who"; a restart mid-brew leaves an incomplete
  record; a full disk or unwritable folder never stops a brew or the link.
- Page: the list, a brew, an unreadable file, the verdict saved, delete.
- Agents: the three tools; delete is not offered.

## Left to the builder

File and package names, the JSON's exact shape (with a version field), the
thresholds for pours, how the chart is drawn, wording.

## Not known

- Whether the machine reports the real water temperature during a brew.
- What state `0x42`, seen once before the first brew, means.
- How a brew started on the machine's dial looks from Pollinator; it has not
  been watched yet. The first one seen should be checked against its record.
