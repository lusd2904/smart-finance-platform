# 构建阶段
FROM node:22-alpine AS builder
WORKDIR /app

# 设置npm镜像源（E7b：可通过 --build-arg NPM_REGISTRY=https://registry.npmjs.org 切回官方源；
# npm ci 会按 package-lock.json 中的 integrity 校验每个包，第三方镜像无法替换包内容）
ARG NPM_REGISTRY=https://registry.npmmirror.com
RUN npm config set registry ${NPM_REGISTRY}

# 先复制依赖清单并安装（利用层缓存）
COPY package.json package-lock.json ./
RUN npm ci

# 复制源代码并执行docker构建命令
COPY . .
RUN [ -f .env.docker ] || cp .env.docker.example .env.docker
# 显式提升构建阶段 Node 堆上限，避免低内存（~2GiB）Docker VM 中 V8 默认 ~1GiB 上限触发 Vite OOM
ARG NODE_MAX_OLD_SPACE_SIZE=2048
ENV NODE_OPTIONS=--max-old-space-size=${NODE_MAX_OLD_SPACE_SIZE}
RUN npm run build:docker

# 运行阶段：非root nginx，统一监听8080
FROM nginxinc/nginx-unprivileged:1.30-alpine
WORKDIR /usr/share/nginx/html

# 复制构建产物
COPY --from=builder /app/dist .

# 复制nginx配置（listen 8080；compose 场景由挂载的变体配置覆盖）
COPY bin/nginx.docker.conf /etc/nginx/conf.d/default.conf

# 暴露端口
EXPOSE 8080

# 启动nginx
CMD ["nginx", "-g", "daemon off;"]