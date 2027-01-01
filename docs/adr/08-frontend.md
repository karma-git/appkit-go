# AppKit-08 — Shared application screens

**Status** Accepted for the pilot

## Context

A learner answers the same questions in a browser, a Telegram Mini App and a phone app. Four screen implementations would give four places to fix a lost selection or an inaccessible error. The original HTML concept established the seaside illustration, word hierarchy and palettes. It provided no evidence of working navigation, persistence or native behavior.

## Decision

Share routes, screens and behavior where tasks match. A product owns its visual language, domain state, screens and customized controls. Keep the Greek word and choice order recognizable. Put the bay beside the exercise on desktop and above it on narrow displays. Preserve state when width or theme changes. Adapt keyboard focus, touch targets, safe areas and Back behavior to the host.

Use strict TypeScript for the screen and generated HTTP types. React Native with Expo supplies controls and native builds. Expo Router maps files to links and platform navigation. Metro bundles the same source with React Native Web for both browser hosts. Uniwind applies Tailwind CSS 4 utilities. Start with locally adapted React Native Reusables sources and six controls covering button, field, card, option group, progress and feedback. Use scalable system fonts for Greek, Cyrillic and Latin, semantic day and night colors, focus indicators, text alongside status symbols and no required motion.

Copy the independent starter manually or through the future opt-in [CLI handoff](https://github.com/karma-git/appkit-go/issues/5). Generated code belongs to its consumer. Keep sample content outside the starter. Export one static SPA for browser and Mini App. Hosts serve files first and return the shell for known UI routes only. Keep API and missing file errors intact. Build iOS and Android separately.

One product account owns progress. The server verifies Telegram launch data, resolves explicit bindings, authorizes requests and grades answers. A bearer represents a session and a Telegram ID identifies a transport principal. Neither owns the lesson. Begin with a companion opening the Mini App. A product could add full-chat exercises against the same contract. The [Telegram adapter](https://github.com/karma-git/appkit-go/issues/6), bot operation and production linking are separate work.

## Alternatives

- Browser-only React with Vite suits DOM-heavy tools without native delivery. SSR suits indexed public content or server-rendered first responses.
- Separate native clients suit divergent tasks or deep device integrations. Use platform-specific Expo UI controls selectively for system pickers or menus when conventions outweigh identical rendering.
- NativeWind fits an existing NativeWind codebase. Tamagui fits a product adopting a larger component and token system. Either adds migration and testing work to this small Uniwind surface.

## Consequences

The team maintains one flow and tests each host. Shared rendering still requires device checks for typography, accessibility and navigation. Revisit the architecture if tasks diverge, search indexing becomes essential or measured platform limitations outweigh shared maintenance. Extract packages only after a second independent consumer demonstrates reuse.

## Verification

The [pilot guide](../frontend.md) separates Chrome, simulated Telegram, native bundles and outstanding device validation. The browser test submits in a synthetic Mini App, reads through separate browser and mobile sessions and exercises an isolated account. No production login or real Telegram result is inferred.

## Implementation

- [Independent starter](../../templates/expo/docs/README.md), [controls](../../templates/expo/ui.tsx) and [composition](../../examples/greek-drill/compose.sh)
- [Exercise](../../examples/greek-drill/app/lesson/start.tsx), [palette](../../examples/greek-drill/palette.ts) and [host boundary](../../examples/greek-drill/host.ts)
- [OpenAPI](../../examples/greek-drill/openapi.json), [fixture](../../examples/greek-drill/fixture.mjs) and [tests](../../examples/greek-drill/lesson.test.mjs)
