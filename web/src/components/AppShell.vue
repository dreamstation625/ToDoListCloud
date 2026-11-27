<script setup lang="ts">
import { computed } from 'vue'
import { RouterLink, useRouter } from 'vue-router'
import { useAuthStore } from '@/stores/auth'

const auth = useAuthStore()
const router = useRouter()

const nav = [
  { name: 'my-day', label: '我的一天', to: '/' },
  { name: 'tasks', label: '全部任务', to: '/tasks' },
  { name: 'trash', label: '回收站', to: '/trash' },
  { name: 'settings', label: '设置', to: '/settings' },
]

const username = computed(() => auth.user?.username ?? '')

async function signOut() {
  await auth.logout()
  await router.replace({ name: 'login' })
}
</script>

<template>
  <div class="shell">
    <aside class="sidebar">
      <div class="brand">ToDoListCloud</div>

      <nav class="nav">
        <RouterLink
          v-for="item in nav"
          :key="item.name"
          :to="item.to"
          class="nav-item"
          active-class="active"
          :exact-active-class="item.to === '/' ? 'active' : ''"
        >
          {{ item.label }}
        </RouterLink>
      </nav>

      <div class="footer">
        <span class="user">{{ username }}</span>
        <button class="btn-ghost signout" type="button" @click="signOut">
          退出
        </button>
      </div>
    </aside>

    <main class="content">
      <slot />
    </main>
  </div>
</template>

<style scoped>
.shell {
  display: grid;
  grid-template-columns: 208px 1fr;
  min-height: 100%;
}

.sidebar {
  display: flex;
  flex-direction: column;
  gap: 20px;
  padding: 20px 14px;
  background: var(--bg-subtle);
  border-right: 1px solid var(--border);
}

.brand {
  padding: 0 8px;
  font-size: 14px;
  font-weight: 600;
  letter-spacing: -0.01em;
}

.nav {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.nav-item {
  padding: 7px 10px;
  border-radius: var(--radius-sm);
  color: var(--text-muted);
  font-size: 13.5px;
}

.nav-item:hover {
  background: var(--bg-elevated);
  color: var(--text);
  text-decoration: none;
}

.nav-item.active {
  background: var(--accent-soft);
  color: var(--accent);
  font-weight: 500;
}

.footer {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-top: auto;
  padding: 0 8px;
  font-size: 12.5px;
  color: var(--text-muted);
}

.user {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.signout {
  padding: 4px 8px;
  border: 1px solid var(--border);
  border-radius: var(--radius-sm);
  background: transparent;
  color: var(--text-muted);
  font-size: 12.5px;
}

.signout:hover {
  background: var(--bg-elevated);
  color: var(--text);
}

.content {
  padding: 28px 32px;
  overflow-y: auto;
}

@media (max-width: 720px) {
  .shell {
    grid-template-columns: 1fr;
    grid-template-rows: auto 1fr;
  }

  .sidebar {
    flex-direction: row;
    align-items: center;
    gap: 12px;
    padding: 10px 14px;
    border-right: none;
    border-bottom: 1px solid var(--border);
    overflow-x: auto;
  }

  .nav {
    flex-direction: row;
  }

  .footer {
    margin-top: 0;
    margin-left: auto;
    padding: 0;
  }

  .content {
    padding: 20px 16px;
  }
}
</style>