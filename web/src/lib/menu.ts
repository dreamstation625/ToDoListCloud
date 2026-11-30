/**
 * 右键菜单的菜单项。
 *
 * 单独放一个文件而不是写在 ContextMenu.vue 的 `<script setup>` 里：
 * `<script setup>` 只能导出组件本身，导不出类型，调用方 `import type`
 * 会报「没有导出成员」。另开一个正常 `<script>` 块也行，但那样编辑器和
 * 打包器对同一个文件里两套模块语义的处理容易出现理解偏差；一个纯类型
 * 文件最简单。
 */
export interface MenuItem {
  /** 唯一标识，也是测试里点击的锚点。 */
  key: string
  label: string
  /** 右侧的快捷键提示，纯展示。 */
  hint?: string
  /** 危险动作（删除之类）用警示色。 */
  danger?: boolean
  disabled?: boolean
  /** 在这一项之前画一条分隔线。第一项上无效。 */
  divider?: boolean
}