FROM node:26-alpine AS builder

WORKDIR /web

COPY web/package.json web/package-lock.json ./
RUN npm ci

COPY web/ ./
RUN npm run build

FROM nginx:alpine

COPY --from=builder /web/dist /usr/share/nginx/html
COPY web/nginx.conf /etc/nginx/conf.d/default.conf
# Agent install scripts, published at /install/ for one-command installs.
COPY deploy/install-agent.sh deploy/install-agent.ps1 /usr/share/nginx/html/install/

EXPOSE 80

# 127.0.0.1, not localhost: in current alpine images localhost resolves to
# ::1 first, but nginx.conf listens on IPv4 only, so the check would fail.
HEALTHCHECK --interval=10s --timeout=3s \
  CMD wget -qO- http://127.0.0.1/index.html || exit 1
