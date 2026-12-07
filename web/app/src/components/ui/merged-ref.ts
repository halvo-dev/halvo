import { type Ref, type RefCallback, useCallback } from "react"

function assign<T>(ref: Ref<T> | undefined, element: T | null): () => void {
  if (typeof ref === "function") {
    const cleanup = ref(element)
    return typeof cleanup === "function" ? cleanup : () => ref(null)
  }
  if (ref === null || ref === undefined) return () => {}
  ref.current = element
  return () => {
    ref.current = null
  }
}

/**
 * One ref callback that feeds two refs (objects or callbacks, React 19
 * cleanup functions included), so a component keeps its own ref and still
 * honours the caller's.
 */
export function useMergedRef<T>(a: Ref<T> | undefined, b: Ref<T> | undefined): RefCallback<T> {
  return useCallback(
    (element: T | null) => {
      const cleanA = assign(a, element)
      const cleanB = assign(b, element)
      return () => {
        cleanA()
        cleanB()
      }
    },
    [a, b]
  )
}
