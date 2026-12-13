import { defineConfig, type ProxyOptions } from "vite";
import react from "@vitejs/plugin-react";

// The backend's CSRF check (server/internal/api/csrf.go) accepts
// cookie-authenticated writes only from the request's own origin. The
// proxy points Host at the backend, so tell it the origin the browser
// used (localhost:5173) the same way nginx does in production.
const backend: ProxyOptions = {
  target: "http://localhost:8080",
  configure: (proxy) => {
    proxy.on("proxyReq", (proxyReq, req) => {
      if (req.headers.host) {
        proxyReq.setHeader("X-Forwarded-Host", req.headers.host);
        proxyReq.setHeader("X-Forwarded-Proto", "http");
      }
    });
  },
};

export default defineConfig({
  plugins: [react()],
  server: {
    proxy: {
      "/api": backend,
      "/agent": backend,
    },
  },
});
