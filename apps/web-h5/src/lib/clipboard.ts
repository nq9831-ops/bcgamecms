// 复制文本：优先使用 Clipboard API，失败时降级为 document.execCommand('copy')。
// 返回是否成功，调用方据此决定 toast 文案。
// 原实现位于 features/agent/clipboard.ts，钱包链上收款地址复制同样需要降级路径，收敛到 lib。
export async function copyText(text: string): Promise<boolean> {
  try {
    if (typeof navigator !== 'undefined' && navigator.clipboard) {
      await navigator.clipboard.writeText(text)
      return true
    }
  } catch {
    // 权限被拒或非安全上下文，走降级分支。
  }

  if (typeof document === 'undefined') return false

  try {
    const textarea = document.createElement('textarea')
    textarea.value = text
    textarea.setAttribute('readonly', '')
    textarea.style.position = 'fixed'
    textarea.style.top = '0'
    textarea.style.opacity = '0'
    document.body.appendChild(textarea)
    textarea.select()
    const copied =
      typeof document.execCommand === 'function' && document.execCommand('copy')
    textarea.remove()
    return copied
  } catch {
    return false
  }
}
