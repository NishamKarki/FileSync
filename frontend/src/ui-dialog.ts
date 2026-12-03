import { AlertTriangle, Info, Pencil } from 'lucide';
import { createLucideIcon } from './icons';

export interface ConfirmDialogOptions {
    title: string;
    message: string;
    confirmLabel?: string;
    cancelLabel?: string;
    variant?: 'danger' | 'primary';
}

export interface AlertDialogOptions {
    title: string;
    message: string;
    buttonLabel?: string;
}

export interface PromptDialogOptions {
    title: string;
    message?: string;
    defaultValue?: string;
    placeholder?: string;
    confirmLabel?: string;
    cancelLabel?: string;
}

export interface ToastOptions {
    title?: string;
    message: string;
    variant?: 'info' | 'success' | 'error';
    durationMs?: number;
}

let activeDialog: HTMLDialogElement | null = null;
let toastContainer: HTMLDivElement | null = null;

function ensureToastContainer(): HTMLDivElement {
    if (toastContainer && document.body.contains(toastContainer)) {
        return toastContainer;
    }
    const container = document.createElement('div');
    container.className = 'fs-toast-container';
    container.setAttribute('aria-live', 'polite');
    document.body.appendChild(container);
    toastContainer = container;
    return container;
}

/**
 * showToast renders a non-blocking in-app notification in the bottom-right corner.
 */
export function showToast(options: ToastOptions): void {
    const container = ensureToastContainer();
    const toast = document.createElement('div');
    toast.className = `fs-toast fs-toast-${options.variant ?? 'info'}`;
    toast.setAttribute('role', 'status');

    const body = document.createElement('div');
    body.className = 'fs-toast-copy';
    if (options.title) {
        const heading = document.createElement('strong');
        heading.className = 'fs-toast-title';
        heading.textContent = options.title;
        body.appendChild(heading);
    }
    const msg = document.createElement('span');
    msg.className = 'fs-toast-message';
    msg.textContent = options.message;
    body.appendChild(msg);

    const closeBtn = document.createElement('button');
    closeBtn.type = 'button';
    closeBtn.className = 'fs-toast-close';
    closeBtn.setAttribute('aria-label', 'Dismiss notification');
    closeBtn.textContent = '×';

    const dismiss = () => {
        toast.classList.add('is-leaving');
        window.setTimeout(() => toast.remove(), 160);
    };
    closeBtn.addEventListener('click', dismiss);

    toast.append(body, closeBtn);
    container.appendChild(toast);

    const duration = options.durationMs ?? 4500;
    if (duration > 0) {
        window.setTimeout(dismiss, duration);
    }
}

function createDialogShell(
    title: string,
    message: string,
    variant: 'danger' | 'primary' | 'prompt',
): { dialog: HTMLDialogElement; body: HTMLDivElement; footer: HTMLDivElement } {
    if (activeDialog) {
        activeDialog.close();
        activeDialog.remove();
        activeDialog = null;
    }

    const dialog = document.createElement('dialog');
    dialog.className = 'fs-modal-dialog';
    dialog.setAttribute('aria-modal', 'true');

    const header = document.createElement('div');
    header.className = 'fs-modal-header';

    const iconWrap = document.createElement('span');
    iconWrap.className = `fs-modal-icon is-${variant}`;
    iconWrap.setAttribute('aria-hidden', 'true');
    const iconNode = variant === 'danger'
        ? createLucideIcon(AlertTriangle, { size: 18 })
        : variant === 'prompt'
            ? createLucideIcon(Pencil, { size: 18 })
            : createLucideIcon(Info, { size: 18 });
    iconWrap.appendChild(iconNode);

    const titleEl = document.createElement('h3');
    titleEl.className = 'fs-modal-title';
    titleEl.textContent = title;
    header.append(iconWrap, titleEl);

    const body = document.createElement('div');
    body.className = 'fs-modal-body';
    if (message) {
        const messageEl = document.createElement('p');
        messageEl.className = 'fs-modal-message';
        messageEl.textContent = message;
        body.appendChild(messageEl);
    }

    const footer = document.createElement('div');
    footer.className = 'fs-modal-footer';

    dialog.append(header, body, footer);
    document.body.appendChild(dialog);
    activeDialog = dialog;

    return { dialog, body, footer };
}

/**
 * showConfirmDialog displays a custom FileSync confirmation modal instead of native window.confirm.
 */
export function showConfirmDialog(options: ConfirmDialogOptions): Promise<boolean> {
    const previousFocus = document.activeElement as HTMLElement | null;
    const variant = options.variant ?? 'primary';
    const { dialog, footer } = createDialogShell(options.title, options.message, variant);

    return new Promise(resolve => {
        let settled = false;
        const finish = (result: boolean) => {
            if (settled) return;
            settled = true;
            dialog.close();
            dialog.remove();
            if (activeDialog === dialog) activeDialog = null;
            previousFocus?.focus?.();
            resolve(result);
        };

        const cancelBtn = document.createElement('button');
        cancelBtn.type = 'button';
        cancelBtn.className = 'fs-modal-btn fs-modal-btn-cancel';
        cancelBtn.textContent = options.cancelLabel ?? 'Cancel';
        cancelBtn.addEventListener('click', () => finish(false));

        const confirmBtn = document.createElement('button');
        confirmBtn.type = 'button';
        confirmBtn.className = `fs-modal-btn ${variant === 'danger' ? 'fs-modal-btn-danger' : 'fs-modal-btn-primary'}`;
        confirmBtn.textContent = options.confirmLabel ?? 'Confirm';
        confirmBtn.addEventListener('click', () => finish(true));

        footer.append(cancelBtn, confirmBtn);

        dialog.addEventListener('cancel', event => {
            event.preventDefault();
            finish(false);
        });
        dialog.addEventListener('click', event => {
            if (event.target === dialog) finish(false);
        });

        dialog.showModal();
        if (variant === 'danger') {
            cancelBtn.focus();
        } else {
            confirmBtn.focus();
        }
    });
}

/**
 * showAlertDialog displays a custom FileSync alert modal instead of native window.alert.
 */
export function showAlertDialog(options: AlertDialogOptions): Promise<void> {
    const previousFocus = document.activeElement as HTMLElement | null;
    const { dialog, footer } = createDialogShell(options.title, options.message, 'primary');

    return new Promise(resolve => {
        let settled = false;
        const finish = () => {
            if (settled) return;
            settled = true;
            dialog.close();
            dialog.remove();
            if (activeDialog === dialog) activeDialog = null;
            previousFocus?.focus?.();
            resolve();
        };

        const okBtn = document.createElement('button');
        okBtn.type = 'button';
        okBtn.className = 'fs-modal-btn fs-modal-btn-primary';
        okBtn.textContent = options.buttonLabel ?? 'OK';
        okBtn.addEventListener('click', finish);

        footer.append(okBtn);
        dialog.addEventListener('cancel', event => {
            event.preventDefault();
            finish();
        });
        dialog.addEventListener('click', event => {
            if (event.target === dialog) finish();
        });

        dialog.showModal();
        okBtn.focus();
    });
}

/**
 * showPromptDialog displays a custom FileSync input modal instead of native window.prompt.
 */
export function showPromptDialog(options: PromptDialogOptions): Promise<string | null> {
    const previousFocus = document.activeElement as HTMLElement | null;
    const { dialog, body, footer } = createDialogShell(options.title, options.message ?? '', 'prompt');

    const input = document.createElement('input');
    input.type = 'text';
    input.className = 'fs-modal-input';
    input.value = options.defaultValue ?? '';
    if (options.placeholder) input.placeholder = options.placeholder;
    input.autocomplete = 'off';
    body.appendChild(input);

    return new Promise(resolve => {
        let settled = false;
        const finish = (value: string | null) => {
            if (settled) return;
            settled = true;
            dialog.close();
            dialog.remove();
            if (activeDialog === dialog) activeDialog = null;
            previousFocus?.focus?.();
            resolve(value);
        };

        const cancelBtn = document.createElement('button');
        cancelBtn.type = 'button';
        cancelBtn.className = 'fs-modal-btn fs-modal-btn-cancel';
        cancelBtn.textContent = options.cancelLabel ?? 'Cancel';
        cancelBtn.addEventListener('click', () => finish(null));

        const confirmBtn = document.createElement('button');
        confirmBtn.type = 'button';
        confirmBtn.className = 'fs-modal-btn fs-modal-btn-primary';
        confirmBtn.textContent = options.confirmLabel ?? 'Save';
        confirmBtn.addEventListener('click', () => finish(input.value));

        input.addEventListener('keydown', event => {
            if (event.key === 'Enter') {
                event.preventDefault();
                finish(input.value);
            }
        });

        footer.append(cancelBtn, confirmBtn);
        dialog.addEventListener('cancel', event => {
            event.preventDefault();
            finish(null);
        });
        dialog.addEventListener('click', event => {
            if (event.target === dialog) finish(null);
        });

        dialog.showModal();
        input.focus();
        input.select();
    });
}
