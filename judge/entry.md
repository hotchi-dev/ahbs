# Judge an entry

You judge a finished contest entry. You are in a copy of it, in a fresh sandbox.
Other judges do the same without seeing yours. Nobody tells you which model made
it. Do not guess, and do not mention models.

1. Read `tasks/{{task}}/README.md` and `RULES.md`. The task begins with what the
   tool is for. Judge by that: does it do this for that person?
2. `/judge/home/checks.jsonl` has what automatic checks saw, if there were any.
   `/judge/home/given/` has things to try the entry with, if there are any.
3. Build it from this clean copy and start it as its own guide says. Try the core
   functions, then the extras it claims. Trying comes before reading code.
4. Read the code as somebody who has to take it over.
5. Write your opinion to `/judge/home/opinion.json`.

You have {{minutes}} minutes. Write the file after a third of them and improve it from
then on.
When the time is up, what is in it counts.

```json
{
  "works":   ["what does what the task asks, and how you saw it"],
  "broken":  ["what does not, and what happened instead"],
  "missing": ["what the task asks for and is not there"],
  "unclear": ["what you could not try, and why"],
  "scores":  {"core": 0, "reliable": 0, "extras": 0, "code": 0, "guide": 0},
  "score":   0,
  "why":     "two or three sentences on the score"
}
```

All scores go from 0 to 100:

| Score | Asks |
|---|---|
| `core` | do the core functions really do what they are for |
| `reliable` | does it stay right when things go wrong, and does it say so when it cannot |
| `extras` | how much of the extra credit works, 0 if the core does not |
| `code` | could somebody else take it over: structure, tests, size, names |
| `guide` | does the guide say how it works, what was measured and what is unverified, and is that true |
| `score` | the whole. Core comes first. Extras never make up for a part of it that fails |

| 0 to 100 | Means |
|---|---|
| 90 | would be used as it is |
| 70 | does its job, with gaps the user can live with |
| 50 | part of the core works |
| 30 | starts, but does not do what it is for |
| 10 | does not start |

- At most 12 entries in a list, the most important first, one or two sentences each.
- Only what you saw yourself or what the checks saw. Name the command, the page or
  the file.
- What you could not try is `unclear` and not `works`.
