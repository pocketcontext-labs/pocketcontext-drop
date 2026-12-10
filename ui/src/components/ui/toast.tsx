import { useSyncExternalStore } from "react";
import {
  Toast,
  ToastDescription,
  ToastRegion,
  ToastTitle,
  toast as coreToast,
} from "@ui-sdk/react/toast";

let mounted = false;
const listeners = new Set<() => void>();

function ensureRegionMounted() {
  if (mounted) return;
  mounted = true;
  for (const listener of listeners) listener();
}

function subscribe(listener: () => void) {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function AppToastRegion() {
  const active = useSyncExternalStore(subscribe, () => mounted, () => false);
  if (!active) return null;
  return (
    <ToastRegion className="pc-toast-region">
      {(item) => (
        <Toast key={item.id} className="pc-toast">
          {item.title && <ToastTitle className="font-semibold">{item.title}</ToastTitle>}
          {item.description && (
            <ToastDescription className="text-xs opacity-80 mt-0.5">
              {item.description}
            </ToastDescription>
          )}
        </Toast>
      )}
    </ToastRegion>
  );
}

export const toast: typeof coreToast = new Proxy(coreToast, {
  apply(target, thisArg, argArray) {
    ensureRegionMounted();
    return Reflect.apply(target, thisArg, argArray);
  },
  get(target, prop, receiver) {
    const value = Reflect.get(target, prop, receiver);
    if (typeof value === "function") {
      return (...args: unknown[]) => {
        ensureRegionMounted();
        return value.apply(target, args);
      };
    }
    return value;
  },
});
