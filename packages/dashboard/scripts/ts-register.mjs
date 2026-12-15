// Registers ts-hooks.mjs; passed to node with --import by scripts/test.mjs.
import { register } from "node:module";

register(new URL("./ts-hooks.mjs", import.meta.url));
