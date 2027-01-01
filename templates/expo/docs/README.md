# Expo starter

Use Node 24.18.0, npm 11.16.0 and local Google Chrome. Run in this directory.

```sh
npm ci
npm run typecheck
npm run lint
npm run web
npm test
npm start
```

The Chrome test intercepts requests and serves the exported dist files. Metro starts with npm start. Press w for web. For native bundle checks run
`npx expo export -p ios -p android --output-dir native`. Use a disposable copy with Android Studio or Xcode on macOS for `npx expo run:android` or `npx expo run:ios`. Set your own identifiers in app.json before installing. The example name and layout stay in memory.

Edit ui.tsx for neutral color tokens and shared controls, global.css for Tailwind 4 and app/ for Expo Router routes. Keep NOTICE with adaptations of the [card](https://reactnativereusables.com/r/nativewind/card.json) and [input](https://reactnativereusables.com/r/nativewind/input.json). The lockfile uses compact JSON to fit the repository file size limit. Review npm audit before adopting this pilot for production.
