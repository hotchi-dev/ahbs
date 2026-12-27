---
name: ahbs
description: Produce the AHBS (Agent Hackathon and Benchmark Sandbox) results PDF and interactive web page from hackathon runs. Collects container traces, tokens, ratings and hidden-check outcomes, draws the dark study PDF and checks it against the raw rows. Use after a hackathon round or to redo its PDF.
---

# AHBS results PDF

Turns one round of agent coding runs into a dark PDF, in a fixed order:
averages and outcome first, charts next, study details after them, every raw
run last. The rules of the round itself, the turn hook and the machine plan
are in the [rules](../../RULES.md).

`S=skills/ahbs/scripts/study.sh` below. Needs Go, a C compiler, cairo, the Lato
font and poppler.

## 1. Choose the comparison

Make a folder with a `study.json`. Copy
[references/example/study.json](references/example/study.json) and edit it. Its
numbers are made up.

| `compare` | Use when | Pages | At most |
|---|---|---|---|
| `language` (default) | languages are the question, whoever built it | averages, noise, container, app memory, ratings, details, raw data per program | 8 |
| `model` | models are the question and each program has its own languages, as in this round | averages by model, averages by language, every model in every language, noise, ratings against cost, tokens, container, app memory and speed, details, raw data per program | 12 |

For `model`, leave out the top-level `languages`, set `languages` on each
program, and list 2 to 4 `models`. Give the largest memory and CPU limit as
`memory_cap_mib` and `cpu_cap`.

In `forbid`, list names that must not appear in a shared PDF, such as host
names and private project names. Home paths, IPv4 addresses and the
common key formats are always refused. That is a safety net, so still read the
PDF before sharing it.

## 2. Collect

After a round run by `launch`, everything is on the organiser's computer:

```sh
bin/launch scores        # writes entries.csv, scores.csv, cells.csv and usage/ to results/
$S round results DIR     # writes DIR/runs.csv from them
```

Runs from elsewhere go in by hand:

```sh
$S peaks HOST ROOT DIR                        # container traces, read over SSH
$S collect DIR ENTRIES SCORES CELLS [USAGE]   # writes DIR/runs.csv
```

- `ROOT` holds a `resources.jsonl` per session: one cgroup sample a second,
  written from outside the sandbox. `scripts/gather/main.go` lists its fields.
- `ENTRIES` has one row per run: `project`, `model`, `effort`, `language`,
  `slot`, `wall_s`, `cpu_s`, `peak_MiB`, `rss` (app memory), `CodeAdded`,
  `test_share`, `observed_input`, `oom_kills`, `workers`.
- `SCORES` has the judge medians: `cell_id`, `median`, and `panel`, `variant`
  and `scale` set to `all_judges`, `primary` and `raw`. A `cell_id` is
  `project/model/effort/language`.
- `CELLS` has the hidden-check result: `cell_id` and `withheld_outcome`, one of
  `finished`, `open` or `failed`.
- `USAGE` is a folder of `<slot>.json` files, required for `model`. Copy each
  session's `metered.json` there. The launcher counted it. `usage.json` is the
  harness's own count, which the agent could have edited.
- `rss` and `app_s` may be empty when an entry did not get far enough. The PDF shows a
  dash and leaves it out of averages.
- With several runs per combination, add a `repeat` column to `ENTRIES` and end
  each `cell_id` with `/<repeat>`. Add `app_s` when app speed was measured.
- Add a `machine` column when runs were spread out. A set of models split over
  machines is refused. Languages split over machines leave the language test.
- For memory over time add `own_MiB`, `own_avg_MiB`, `rss_avg`, `rss_own` and
  `rss_own_avg`: the container's highest and average without the file cache that can go
  at once, then the app's average, and its highest and average without that cache.
  The container's average with it comes from the trace. A `model` study then shows
  averages and maxima with and without cache, and lists them for every run on one more
  page. So its details have to fit on one page.
- Every run must match exactly one container trace. A token record with an
  unread session or an unpriced model is refused, because its total would be
  too low. Fix the source. Never fill in a number by hand.
- Raw records stay on the machine that made them. Bring back only the tables.

## 3. Write the details page

`details` in `study.json` is the only page you write by hand. Cover:

1. **Design:** what was built, how many runs, what the hidden check does, who
   judged and what they could see.
2. **Incidents:** anything that favoured or hurt some runs, such as a broken
   tool, a killed process or a stalled server.
3. **Limits:** shared hosts, few repeats, missing data, judges who also led.

Set `"break": true` on a section to start a second details page.

Every claim needs a record behind it. Write for a senior developer: short
sentences, numbers with units, no introduction, no mention of who asked.

## 4. Render and check

```sh
$S render DIR     # DIR/study.pdf, DIR/pages/*.png and DIR/study.html
```

`study.html` has the same numbers as an interactive page: filters, every measure as a
chart, two measures against each other, and each run with its memory and CPU over time.
It is one file with the data in it as JSON, so it opens without a network and can be
sent as it is. A reader can save the data from it as CSV or JSON. The course of each run
comes from `DIR/courses.json`, which `round` writes. Without it the page says so.

It stops if a page overflows, a word overlaps or leaves the margin, a table row
differs from `runs.csv`, or a forbidden string appears. The page is checked for the same. Shorten the text rather
than the font. Then look at every page image yourself, because the check cannot
judge whether a chart reads well.

Titles are generated from the data and claim a difference only when it is
clearly wider than shuffled labels. Override one in `titles` only if it says
less than the numbers do, and compare it with the printed facts.

## 5. Hand over

1. Have the wording reviewed before calling it final.
2. Copy the PDF to where the organiser wants it. Do not post it anywhere.
3. Say in the reply what was measured, what was not, and any run left out.

## Reading the result

- Ratings are opinions about code. A high rating does not mean the hidden
  checks pass. For a tool that goes into CI, look at the
  hidden checks first, then app time and memory, then the rating.
- The organiser picks the winner. Give a recommendation with its evidence and what would
  change it.
- Cost is what the tokens would cost at API rates. Subscription runs are not
  billed that way.
- Container memory includes builds, tests and helpers. App memory is the
  finished program only. Never mix them.

## Changing the format

Run `$S test`, then render `references/example` and look at every page.
