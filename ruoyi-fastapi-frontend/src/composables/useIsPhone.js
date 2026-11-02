import { useMediaQuery } from '@vueuse/core'

/** true when viewport < 768px（手机布局）。全局共享一个 media query。 */
let shared = null
export function useIsPhone() {
  if (!shared) shared = useMediaQuery('(max-width: 767.98px)')
  return shared
}
export default useIsPhone
