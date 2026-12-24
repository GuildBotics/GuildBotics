---
name: desktop-e2e
description: Use when running or updating the desktop Playwright E2E specs (desktop/e2e), locally or in a member's isolated environment, and before opening a PR that changes what users see or do on a screen.
---

## What the stack can and cannot verify

- Each stack is a real `browser-test-server` on a temp workspace and HOME. The harness (`desktop/e2e/start-stack.mjs`) blocks the microVM runtime and stubs the AI CLI tools, so a real agent turn or command run is refused by design; specs assert that refusal. Do not loosen the harness to make one pass.
- A preflight failure ("E2E infrastructure failure") means Chromium cannot start on this machine, not a product bug. Report it as an infrastructure failure.

## Before opening a PR that changes a screen

- Run only the related specs, by name: `npm run e2e -- members.spec.ts navigation.spec.ts`. Without names Playwright runs all of them; do that only on explicit request or approval (AGENTS.md).
- Run them in a member's isolated environment. If you already work there, run `npm ci` at the repo root, then `npm run e2e:install -- --only-shell` and the command from `desktop/`. The install keeps the image's Chromium when it matches `package-lock.json` and downloads the matching one otherwise. The download needs `cdn.playwright.dev` and the hosts it redirects to, `storage.googleapis.com` and `playwright.download.prss.microsoft.com`, in the workspace's allowlist. The first run fetches npm and Go dependencies and builds into the repo's `target/`.
- If this machine cannot run `browser-test-server` or Chromium (for example a Windows client), delegate. Write a request file naming the specs, the screens to capture, where to put the images, the secrets to mask and the result to report, then pipe it in: `guildbotics run ask --person <member> < request.txt`. Before opening the PR, push the branch and include the repository, branch and expected commit SHA. For an existing PR, include its URL and expected head SHA. Uncommitted changes are unavailable.
- On a machine that can run it, install Go as specified in `go.mod` and a C compiler, run `npm run e2e:install` once, then run the same command.
- In the PR, record the specs you ran and their results, plus any spec you could not run and why.

## Screenshots for visual changes

- `visual.spec.ts` captures a fixed set of screens only when `GUILDBOTICS_SCREENSHOT_PHASE=before|after` is set. In a workflow run, set `GUILDBOTICS_SCREENSHOT_DIR` to an absolute path in the run's artifact directory.
- To capture a screen outside that set, add the capture to the spec that opens it. Hide tokens and other secrets with Playwright `mask`, then open every image yourself before attaching it (`desktop/docs/screen-design.md`, section 4, 「画像に秘密を写さない」). Never commit the images.

## Real microVM journey (`environment.spec.ts`)

- It runs only when `GUILDBOTICS_E2E_ENVIRONMENT_FROM` names a workspace whose isolated environment is ready on this device. It borrows the device's real runtime, so get the user's approval and run it with the user present. It cannot run inside a member's isolated environment (no nested microVM).

## Viewing the UI live

- The server serves the checkout's `desktop/dist`, so rebuild after a source change before looking at it in a browser.
- With `scripts/dev.sh` (port 8866), start Vite with `GUILDBOTICS_SERVER_PORT=8866 scripts/desktop-dev-frontend.sh`, because Vite's proxy defaults to 7878. A browser session starts only from an entry link: run `guildbotics open --print` with the same port, replace its origin with `http://127.0.0.1:1420` and open it within 60 seconds.
