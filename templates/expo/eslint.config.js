module.exports = [
  ...require("eslint-config-expo/flat"),
  { ignores: ["dist/**", "api.d.ts", "uniwind-types.d.ts"] },
];
