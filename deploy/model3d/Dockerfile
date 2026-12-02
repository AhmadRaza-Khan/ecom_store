# Sooquna 3D model service (specs-v2/68): Node + Chromium (software WebGL).
FROM node:24-bookworm-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends chromium fonts-dejavu-core ca-certificates \
 && rm -rf /var/lib/apt/lists/*
WORKDIR /app
COPY package.json package-lock.json ./
RUN npm ci --omit=dev && npm cache clean --force
COPY server.mjs optimize.mjs ./
COPY page ./page
ENV NODE_ENV=production CHROMIUM_PATH=/usr/bin/chromium PORT=7100
USER node
EXPOSE 7100
HEALTHCHECK --interval=30s --timeout=5s CMD node -e "fetch('http://127.0.0.1:7100/health').then(r=>process.exit(r.ok?0:1),()=>process.exit(1))"
CMD ["node", "server.mjs"]
