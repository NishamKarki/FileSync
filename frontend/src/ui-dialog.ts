// Shared FileSync dialog and toast utilities.
// Provides consistent in-app replacements for native confirm, alert, and
// prompt dialogs, plus lightweight non-blocking toast notifications.

import { AlertTriangle, Info, Pencil } from 'lucide';
import { createLucideIcon } from './icons';


/*
 * Configuration for a confirmation dialog that returns true or false.
 */
export interface ConfirmDialogOptions {
    title: string;
    message: string;
    confirmLabel?: string;
    cancelLabel?: string;
    variant?: 'danger' | 'primary';
}


/*
 * Configuration for a simple informational alert dialog.
 */
export interface AlertDialogOptions {
    title: string;
    message: string;
    buttonLabel?: string;
}


/*
 * Configuration for a text-input prompt dialog.
 */
export interface PromptDialogOptions {
    title: string;
    message?: string;
    defaultValue?: string;
    placeholder?: string;
    confirmLabel?: string;
    cancelLabel?: string;
}


/*
 * Configuration for a temporary non-blocking toast notification.
 */
export interface ToastOptions {
    title?: string;
    message: string;
    variant?: 'info' | 'success' | 'error';
    durationMs?: number;
}


/* Only one modal dialog is kept active at a time. */
let activeDialog: HTMLDialogElement | null = null;


/* Toasts share one container mounted into the document body. */
let toastContainer: HTMLDivElement | null = null;


/*
 * Return the shared toast container, creating and mounting it the first time
 * a notification needs to be displayed.
 */
function ensureToastContainer(): HTMLDivElement {
    if (
        toastContainer &&
        document.body.contains(toastContainer)
    ) {
        return toastContainer;
    }

    const container = document.createElement('div');
    container.className = 'fs-toast-container';

    // Allow assistive technology to announce new notifications politely.
    container.setAttribute('aria-live', 'polite');

    document.body.appendChild(container);
    toastContainer = container;

    return container;
}


/*
 * Display a non-blocking FileSync notification in the shared toast area.
 * Toasts may be dismissed manually and automatically disappear after the
 * configured duration.
 */
export function showToast(options: ToastOptions): void {
    const container = ensureToastContainer();

    const toast = document.createElement('div');
    toast.className =
        `fs-toast fs-toast-${options.variant ?? 'info'}`;
    toast.setAttribute('role', 'status');


    // Build the optional title and required notification message.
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


    // Every toast includes a manual close control.
    const closeBtn = document.createElement('button');
    closeBtn.type = 'button';
    closeBtn.className = 'fs-toast-close';
    closeBtn.setAttribute(
        'aria-label',
        'Dismiss notification',
    );
    closeBtn.textContent = '×';


    /*
     * Apply the leaving style before removing the element so CSS can animate
     * the dismissal instead of making the toast disappear instantly.
     */
    const dismiss = () => {
        toast.classList.add('is-leaving');

        window.setTimeout(
            () => toast.remove(),
            160,
        );
    };

    closeBtn.addEventListener('click', dismiss);


    toast.append(body, closeBtn);
    container.appendChild(toast);


    /*
     * A positive duration automatically dismisses the notification.
     * Setting durationMs to 0 or a negative value leaves it visible until
     * the user closes it.
     */
    const duration =
        options.durationMs ?? 4500;

    if (duration > 0) {
        window.setTimeout(
            dismiss,
            duration,
        );
    }
}


/*
 * Build the common structure shared by confirmation, alert, and prompt
 * dialogs. The caller adds the appropriate buttons and any input controls.
 */
function createDialogShell(
    title: string,
    message: string,
    variant: 'danger' | 'primary' | 'prompt',
): {
    dialog: HTMLDialogElement;
    body: HTMLDivElement;
    footer: HTMLDivElement;
} {

    /*
     * FileSync only allows one shared modal at a time. Remove an existing
     * dialog before constructing the next one.
     */
    if (activeDialog) {
        activeDialog.close();
        activeDialog.remove();
        activeDialog = null;
    }


    const dialog = document.createElement('dialog');
    dialog.className = 'fs-modal-dialog';
    dialog.setAttribute('aria-modal', 'true');


    // Header contains a variant-specific icon and the supplied dialog title.
    const header = document.createElement('div');
    header.className = 'fs-modal-header';

    const iconWrap = document.createElement('span');
    iconWrap.className = `fs-modal-icon is-${variant}`;
    iconWrap.setAttribute('aria-hidden', 'true');


    /*
     * Danger dialogs use a warning icon, prompts use a pencil, and normal
     * informational dialogs use the Info icon.
     */
    const iconNode =
        variant === 'danger'
            ? createLucideIcon(
                AlertTriangle,
                { size: 18 },
            )
            : variant === 'prompt'
                ? createLucideIcon(
                    Pencil,
                    { size: 18 },
                )
                : createLucideIcon(
                    Info,
                    { size: 18 },
                );

    iconWrap.appendChild(iconNode);


    const titleEl = document.createElement('h3');
    titleEl.className = 'fs-modal-title';
    titleEl.textContent = title;

    header.append(
        iconWrap,
        titleEl,
    );


    // The body receives the shared message and any controls added by callers.
    const body = document.createElement('div');
    body.className = 'fs-modal-body';

    if (message) {
        const messageEl = document.createElement('p');
        messageEl.className = 'fs-modal-message';
        messageEl.textContent = message;

        body.appendChild(messageEl);
    }


    // Action buttons are added to the footer by the specific dialog function.
    const footer = document.createElement('div');
    footer.className = 'fs-modal-footer';


    dialog.append(
        header,
        body,
        footer,
    );

    document.body.appendChild(dialog);

    activeDialog = dialog;

    return {
        dialog,
        body,
        footer,
    };
}


/*
 * Display a custom FileSync confirmation modal instead of window.confirm().
 * The returned Promise resolves to true for confirmation and false when the
 * user cancels, presses Escape, or clicks outside the dialog contents.
 */
export function showConfirmDialog(
    options: ConfirmDialogOptions,
): Promise<boolean> {
    const previousFocus =
        document.activeElement as HTMLElement | null;

    const variant =
        options.variant ?? 'primary';

    const { dialog, footer } =
        createDialogShell(
            options.title,
            options.message,
            variant,
        );


    return new Promise(resolve => {
        let settled = false;


        /*
         * Centralize dialog cleanup so every exit path restores focus and
         * resolves the Promise exactly once.
         */
        const finish = (result: boolean) => {
            if (settled) return;

            settled = true;

            dialog.close();
            dialog.remove();

            if (activeDialog === dialog) {
                activeDialog = null;
            }

            previousFocus?.focus?.();

            resolve(result);
        };


        // Secondary action returns false.
        const cancelBtn =
            document.createElement('button');

        cancelBtn.type = 'button';
        cancelBtn.className =
            'fs-modal-btn fs-modal-btn-cancel';

        cancelBtn.textContent =
            options.cancelLabel ?? 'Cancel';

        cancelBtn.addEventListener(
            'click',
            () => finish(false),
        );


        // Primary action returns true.
        const confirmBtn =
            document.createElement('button');

        confirmBtn.type = 'button';

        confirmBtn.className =
            `fs-modal-btn ${variant === 'danger'
                ? 'fs-modal-btn-danger'
                : 'fs-modal-btn-primary'
            }`;

        confirmBtn.textContent =
            options.confirmLabel ?? 'Confirm';

        confirmBtn.addEventListener(
            'click',
            () => finish(true),
        );


        footer.append(
            cancelBtn,
            confirmBtn,
        );


        // Escape behaves the same as selecting Cancel.
        dialog.addEventListener(
            'cancel',
            event => {
                event.preventDefault();
                finish(false);
            },
        );


        // Clicking the native dialog backdrop also cancels the action.
        dialog.addEventListener(
            'click',
            event => {
                if (event.target === dialog) {
                    finish(false);
                }
            },
        );


        dialog.showModal();


        /*
         * Destructive dialogs initially focus Cancel to reduce accidental
         * confirmation. Normal dialogs focus the primary action.
         */
        if (variant === 'danger') {
            cancelBtn.focus();
        } else {
            confirmBtn.focus();
        }
    });
}


/*
 * Display a custom informational FileSync alert instead of window.alert().
 * The Promise resolves after the user acknowledges or dismisses the dialog.
 */
export function showAlertDialog(
    options: AlertDialogOptions,
): Promise<void> {
    const previousFocus =
        document.activeElement as HTMLElement | null;

    const { dialog, footer } =
        createDialogShell(
            options.title,
            options.message,
            'primary',
        );


    return new Promise(resolve => {
        let settled = false;


        // Close the dialog, restore previous focus, and resolve only once.
        const finish = () => {
            if (settled) return;

            settled = true;

            dialog.close();
            dialog.remove();

            if (activeDialog === dialog) {
                activeDialog = null;
            }

            previousFocus?.focus?.();

            resolve();
        };


        const okBtn =
            document.createElement('button');

        okBtn.type = 'button';
        okBtn.className =
            'fs-modal-btn fs-modal-btn-primary';

        okBtn.textContent =
            options.buttonLabel ?? 'OK';

        okBtn.addEventListener(
            'click',
            finish,
        );


        footer.append(okBtn);


        // Escape and backdrop clicks both dismiss informational alerts.
        dialog.addEventListener(
            'cancel',
            event => {
                event.preventDefault();
                finish();
            },
        );

        dialog.addEventListener(
            'click',
            event => {
                if (event.target === dialog) {
                    finish();
                }
            },
        );


        dialog.showModal();
        okBtn.focus();
    });
}


/*
 * Display a custom FileSync text prompt instead of window.prompt().
 * The Promise resolves with the entered text or null when the user cancels.
 */
export function showPromptDialog(
    options: PromptDialogOptions,
): Promise<string | null> {
    const previousFocus =
        document.activeElement as HTMLElement | null;

    const { dialog, body, footer } =
        createDialogShell(
            options.title,
            options.message ?? '',
            'prompt',
        );


    // Build the text field before the Promise so it can be read on Save.
    const input =
        document.createElement('input');

    input.type = 'text';
    input.className = 'fs-modal-input';
    input.value = options.defaultValue ?? '';

    if (options.placeholder) {
        input.placeholder =
            options.placeholder;
    }

    input.autocomplete = 'off';

    body.appendChild(input);


    return new Promise(resolve => {
        let settled = false;


        /*
         * All completion paths use the same cleanup logic.
         * A string represents a submitted value while null represents cancel.
         */
        const finish = (
            value: string | null,
        ) => {
            if (settled) return;

            settled = true;

            dialog.close();
            dialog.remove();

            if (activeDialog === dialog) {
                activeDialog = null;
            }

            previousFocus?.focus?.();

            resolve(value);
        };


        const cancelBtn =
            document.createElement('button');

        cancelBtn.type = 'button';
        cancelBtn.className =
            'fs-modal-btn fs-modal-btn-cancel';

        cancelBtn.textContent =
            options.cancelLabel ?? 'Cancel';

        cancelBtn.addEventListener(
            'click',
            () => finish(null),
        );


        const confirmBtn =
            document.createElement('button');

        confirmBtn.type = 'button';
        confirmBtn.className =
            'fs-modal-btn fs-modal-btn-primary';

        confirmBtn.textContent =
            options.confirmLabel ?? 'Save';

        confirmBtn.addEventListener(
            'click',
            () => finish(input.value),
        );


        // Pressing Enter submits the current input value.
        input.addEventListener(
            'keydown',
            event => {
                if (event.key === 'Enter') {
                    event.preventDefault();
                    finish(input.value);
                }
            },
        );


        footer.append(
            cancelBtn,
            confirmBtn,
        );


        // Escape and backdrop clicks are treated as prompt cancellation.
        dialog.addEventListener(
            'cancel',
            event => {
                event.preventDefault();
                finish(null);
            },
        );

        dialog.addEventListener(
            'click',
            event => {
                if (event.target === dialog) {
                    finish(null);
                }
            },
        );


        dialog.showModal();


        // Focus and select the existing value so it can be replaced quickly.
        input.focus();
        input.select();
    });
}