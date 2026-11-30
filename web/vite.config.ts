import { defineConfig, type Plugin } from 'vite'
import vue from '@vitejs/plugin-vue'
import { fileURLToPath, URL } from 'node:url'
import { copyFileSync, existsSync } from 'node:fs'
import { join } from 'node:path'

/**
 * 构建结束后把 .gitkeep 补回去。
 *
 * 为什么需要：`emptyOutDir: true` 会把 dist 整个清空，而仓库里靠
 * `web/dist/.gitkeep` 占住这个目录——`go:embed all:dist` 要求目录存在，
 * 否则 clone 后直接 `go build` 会报 `pattern all:dist: no matching files found`。
 *
 * 结果是每次 `npm run build` 之后 `git status` 都多一条「删除
 * web/dist/.gitkeep」，提交时稍不留神就把这个前提删掉了。构建产物与
 * 占位文件不是一回事，让构建顺手把它补回来最省心。
 */
function keepDistDir(): Plugin {
  const dist = fileURLToPath(new URL('./dist', import.meta.url))
  const keep = join(dist, '.gitkeep')
  return {
    name: 'keep-dist-dir',
    // 字面量要收窄成 'build'：直接写 apply: 'build' 时 TS 会把它推成
    // string，与 Plugin 类型里的联合字面量对不上而报错。
    apply: 'build' as const,
    closeBundle() {
      if (existsSync(dist) && !existsSync(keep)) {
        copyFileSync(fileURLToPath(new URL('./.gitkeep', import.meta.url)), keep)
      }
    },
  }
}

export default defineConfig({
  plugins: [vue(), keepDistDir()],
  resolve: {
    alias: {
      '@': fileURLToPath(new URL('./src', import.meta.url)),
    },
  },
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    // 源码映射只在开发构建产出，发布包里不带。
    sourcemap: false,
  },
  server: {
    port: 5173,
    proxy: {
      // 开发时把接口转发到本地 Go 服务，保持同源语义。
      '/api': {
        target: 'http://127.0.0.1:8080',
        changeOrigin: false,
      },
      '/healthz': {
        target: 'http://127.0.0.1:8080',
        changeOrigin: false,
      },
    },
  },
})