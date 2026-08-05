import react from "@vitejs/plugin-react";
import { defineConfig, loadEnv } from "vite";

export default defineConfig(({ mode }) => {
  const env = loadEnv(mode, process.cwd(), "");

  return {
    envPrefix: ["VITE_", "NEXT_PUBLIC_"],
    plugins: [react()],
    server: {
      host: "127.0.0.1",
      port: Number(env.MUX_AGENT_WEB_PORT) || 3000,
      strictPort: true,
      proxy: {
        "/api": {
          target:
            env.MUX_AGENT_API_URL ||
            `http://${env.MUX_AGENT_HOST || "127.0.0.1"}:${
              env.MUX_AGENT_PORT || "8787"
            }`,
          changeOrigin: true,
        },
      },
    },
    build: {
      outDir: "backend/internal/webui/dist",
      emptyOutDir: true,
    },
  };
});
