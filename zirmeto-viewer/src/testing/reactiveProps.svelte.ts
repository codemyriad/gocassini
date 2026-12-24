// Props a test can change after mount(): writing a field updates the mounted
// component, as a parent's new prop value would.
export function reactiveProps<T extends Record<string, unknown>>(props: T): T {
  const state = $state(props);
  return state;
}
