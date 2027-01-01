# Expo starter and Greek Drill

[AppKit-08 — Shared application screens](adr/08-frontend.md) describes the pilot. Use Node 24.18.0, npm 11.16.0 and local Google Chrome. Run these commands from a clean checkout. Each destination must be new.

## Independent copy

```sh
work=$(mktemp -d)
cp -R templates/expo "$work/starter"
(cd "$work/starter" && npm ci && npm run typecheck && npm run lint && npm run web && npm test)
```

See the [standalone instructions](../templates/expo/docs/README.md). The neutral workspace preview has no demo imports. Keep the upstream NOTICE when copying.

## Lesson

```sh
sh examples/greek-drill/compose.sh "$work/drill"
cd "$work/drill"
npm ci
npx openapi-typescript openapi.json -o "$work/api.d.ts"
cmp api.d.ts "$work/api.d.ts"
npm run typecheck
npm run lint
npm run web
npm test
node fixture.mjs
```

Open [the lesson](http://127.0.0.1:4173/lesson/start). Stop with Ctrl+C. The script overlays product routes and fixtures in the copy. Edit source files in the repository and repeat in a fresh directory. To change themes edit [palette.ts](../examples/greek-drill/palette.ts). The screen keeps selection and feedback while changing width or palette. Use Tab and Space or tap. The layout scrolls for large text and avoids animated transitions.

The Node fixture uses built-in HTTP and crypto so the Go module stays untouched. Only dist is static. A Go host can register /api/ separately, serve index.html at / and /lesson/start, and use http.FileServer for remaining paths. Never rewrite missing assets or unknown API paths to the shell. No Node production server is required.

## Fixture contract for other transports

[OpenAPI](../examples/greek-drill/openapi.json) generates the types used by openapi-fetch. Regenerate api.d.ts when changing the contract. The [server](../examples/greek-drill/fixture.mjs) listens on loopback. Keep it disposable and local. Anyone with fixture access may use the browser and mobile shortcuts. These are synthetic test principals only.

- POST /api/session accepts JSON with mode browser or mobile and an empty raw string. Mode telegram requires raw signed initData. The fixture checks [Telegram's data validation scheme](https://core.telegram.org/bots/webapps#validating-data-received-via-the-mini-app) using an ephemeral test key, a five-minute window and one-use hashes. Only tests can issue valid synthetic data. Never use live launch data.
- A 200 response contains a token. Send Authorization with Bearer and that token to /api/answers. Separate browser, mobile and verified Telegram 42 sessions map to the learner. Verified 43 has separate progress. Other verified users have no binding. Restarting the process discards all state.
- GET returns current progress, initially `{"attempt":1,"scores":[]}`. POST `{"attempt":1,"step":0,"choice":1}` grades a zero-based choice and returns progress with 1 for correct and 0 for wrong. Repeating an identical write returns current progress. DELETE with `{"attempt":1}` resets this account and advances the attempt. All successes return 200. Reread after uncertain delivery or a conflict before continuing.
- Errors return JSON null. Expect 400 for malformed input, 401 for missing or invalid authentication including stale or reused launch data, 403 for unlinked users, 405 for unsupported methods, 409 for conflicting order, answers or attempts and 413 for oversized input. Obtain fresh launch data after failed Telegram authentication.

## Evidence and remaining checks

- Chrome tests serve the export, reload /lesson/start, check 404s, try a hint, wrong and correct answers, abort a request, recover, reread and reset. The test records shots/ at 1280 and 390 CSS pixels in both themes plus focus and feedback. See [desktop](../examples/greek-drill/shots/wide.png), [phone](../examples/greek-drill/shots/phone-night.png) and [score](../examples/greek-drill/shots/score.png).
- Simulated Telegram injects a host before boot, checks dark mode, submits an answer and rejects replay. Separate HTTP sessions verify mobile and browser reads and isolation. The optional [bridge](../examples/greek-drill/host.ts) expects a host-provided Telegram.WebApp for events. Raw launch data alone permits exchange only. Real Telegram, Back, viewport and inset changes still require a separately authorized test host and backend.
- In either copy run `npx expo export -p ios -p android --output-dir native` to check Hermes bundles. These checks do not install binaries. For preview start the lesson fixture in another terminal. Use `adb reverse tcp:4173 tcp:4173` on an Android emulator or USB device and run `npx expo run:android`. On macOS use `npx expo run:ios` with a simulator. For a physical iPhone use a separately secured test endpoint via EXPO_PUBLIC_API_URL and `npx expo run:ios --device`. Keep credentials out of public variables.
- No emulator, simulator or physical device was exercised. Verify native network policy, starter://lesson/start, platform Back, system font scaling, screen readers and safe areas there. Review dependency advisories before adoption. The pinned SDK 54 graph reported 15 moderate and 8 high findings in npm audit. Several suggested fixes switch major framework versions.
