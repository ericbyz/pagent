// Promise-based confirm/prompt dialogs, rendered by PDialogHost.
// Replaces native window.confirm / window.prompt, which cannot be themed
// and break the app's visual language.
import { reactive } from "vue";

export interface ConfirmOptions {
  title: string;
  message?: string;
  confirmLabel?: string;
  cancelLabel?: string;
  danger?: boolean;
}

export interface PromptOptions {
  title: string;
  message?: string;
  value?: string;
  placeholder?: string;
  confirmLabel?: string;
  cancelLabel?: string;
}

export const dialogState = reactive({
  confirm: null as null | (ConfirmOptions & { resolve: (ok: boolean) => void }),
  prompt: null as null | (PromptOptions & { resolve: (value: string | null) => void }),
});

export function confirmDialog(options: ConfirmOptions): Promise<boolean> {
  return new Promise((resolve) => {
    dialogState.confirm = { ...options, resolve };
  });
}

export function promptDialog(options: PromptOptions): Promise<string | null> {
  return new Promise((resolve) => {
    dialogState.prompt = { ...options, resolve };
  });
}

export function settleConfirm(ok: boolean) {
  dialogState.confirm?.resolve(ok);
  dialogState.confirm = null;
}

export function settlePrompt(value: string | null) {
  dialogState.prompt?.resolve(value);
  dialogState.prompt = null;
}
