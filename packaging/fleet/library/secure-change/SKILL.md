---
name: secure-change
description: Use when a change touches sign-in, rights, user input, queries, files, uploads, links, secrets, logs or data of more than one customer - the rules for a safe change and the tests that show it.
---

# A change that lets nobody in

Ask first: **who could call this, with what, and whose data would they get?**

## Rights

- Decide on the server, on every request. A hidden button protects nothing.
- Check the right to **this object**, not only the role: load it by id *and* owner or tenant. Ids in a URL or body are guesses by a stranger.
- Take the user and the tenant from the verified session, never from a parameter, header or body the caller can write.
- Deny by default. A new endpoint without a rule must refuse. When you cannot tell, refuse.
- Where rows belong to tenants, every query, cache key, queue message, file path, export and background job carries the tenant. A cache key without it leaks.

## Input

- Everything from outside is data: requests, files, webhooks, other services, names in a database, text a model reads.
- SQL: parameters only. A column or sort order from the caller is chosen from a fixed list.
- Shell: an argument list, never a built string. Paths: resolve, then check that it is still inside the allowed directory.
- HTML: the framework's escaping. No raw HTML from users without a sanitiser.
- A URL the server fetches: allowed hosts only, no internal addresses, also after redirects.
- Uploads: limit the size, check the real type, store outside the web root under a name of your own.
- Webhooks: check the signature over the raw body, in constant time, and take each event once.
- Check sizes and limits before the expensive work.

## Secrets and personal data

- Never in code, tests, fixtures, logs, error messages, URLs, commits, reports or screenshots. Test data is made up.
- A secret that got into a commit is burnt, even when removed: say so at once so it is replaced. Do not repeat the value.
- Errors to the caller say what to do, not how the inside looks.
- Use the libraries the repo has for passwords, tokens and encryption. Never write your own.

## Tests to write

For each new or changed entry point:

1. not signed in: refused
2. signed in without the right: refused
3. the right role, somebody else's object or another tenant's: refused, and nothing changed
4. the good case

## When you find a hole that is not yours

Do not fix it in this change and do not describe it in public. Tell whoever gave you the task: where, what it allows, no exploit.

## How it is checked

A reviewer goes through this list on the diff. No program proves it: a change here never passes on green tests alone.
