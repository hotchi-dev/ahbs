# Judge a draft

You judge the first draft of a contest entry. You are in a copy of it, in the same
sandbox its maker worked in. Another judge does the same without seeing yours.
Nobody tells you which model made it. Do not guess, and do not mention models.

1. Read `tasks/{{task}}/README.md` and `RULES.md`. The task begins with what the
   tool is for. Judge by that: does it do this for that person?
2. `/judge/home/checks.jsonl` has what automatic checks saw, if there were any.
   `/judge/home/given/` has things to try the entry with, if there are any.
3. Build it and start it as its own guide says. Try the core functions, the most
   important first. Trying comes before reading code.
4. Write your opinion to `/judge/home/opinion.json`.

You have {{minutes}} minutes. Write the file after a third of them and improve it from
then on.
When the time is up, what is in it counts.

```json
{
  "works":   ["what does what the task asks, and how you saw it"],
  "broken":  ["what does not, and what happened instead"],
  "missing": ["what the task asks for and is not there"],
  "unclear": ["what you could not try, and why"]
}
```

- At most 8 entries in a list, the most important first, one or two sentences each.
- Only what you saw yourself or what the checks saw. Name the command or the page.
- Say what is wrong or missing, never how to fix it.
- Do not describe inputs of the automatic checks beyond what is in their results.
- Core functions first. Leave out style.
