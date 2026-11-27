import { moduleConfig } from "@prusa/frontend-standards/eslint/module";

import svelteConfig from "./svelte.config.js";

export default [
  // Written by scripts/generate-client.sh from openapi.json.
  { ignores: ["src/client/generated/**"] },
  ...moduleConfig({
    tsconfigRootDir: import.meta.dirname,
    svelteConfig,
  }),
];
