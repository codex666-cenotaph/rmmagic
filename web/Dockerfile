FROM node:22-alpine AS builder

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

HEALTHCHECK --interval=10s --timeout=3s \
  CMD wget -qO- http://localhost/index.html || exit 1
