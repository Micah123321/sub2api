FROM node:22-bookworm-slim AS build
WORKDIR /app
COPY package.json package-lock.json ./
RUN npm ci
COPY . .
RUN npm run build && node tests/check-xboard-rewards-bundle.mjs && npm prune --omit=dev

FROM node:22-bookworm-slim AS runtime
ENV NODE_ENV=production HOST=0.0.0.0 PORT=3180 SQLITE_PATH=/app/data/plugin.sqlite
WORKDIR /app
RUN apt-get update && apt-get install -y --no-install-recommends python3 python3-venv ca-certificates \
    && python3 -m venv /opt/trial-python \
    && /opt/trial-python/bin/pip install --no-cache-dir curl-cffi==0.16.3 \
    && rm -rf /var/lib/apt/lists/*
ENV FREE_TRIAL_PYTHON=/opt/trial-python/bin/python
COPY scripts/check_free_trial.py ./scripts/check_free_trial.py
COPY --from=build /app/package.json ./package.json
COPY --from=build /app/node_modules ./node_modules
COPY --from=build /app/dist ./dist
RUN mkdir -p /app/data && chown -R node:node /app
USER node
EXPOSE 3180
VOLUME ["/app/data"]
CMD ["node", "dist/server/index.js"]
