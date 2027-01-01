import { fileURLToPath } from "node:url";
import { defineConfig } from "vitest/config";

// Mirrors the tsconfig "@/*" path alias so component tests can import app code.
export default defineConfig({
  resolve: {
    alias: [{ find: /^@\//, replacement: fileURLToPath(new URL(".", import.meta.url)) }],
  },
});
