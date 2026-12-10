// Custom modal dialogs (confirm, alert, prompt) and non-blocking toast
// notifications built on native <dialog> elements with focus restoration.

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

let openModalDialogRef: HTMLDialogElement | null = null;
let sharedToastHostEl: HTMLDivElement | null = null;

/**
 * Returns or mounts the shared aria-live container for toast notifications.
 */
function ensureToastHostEl(): HTMLDivElement {
    if (sharedToastHostEl && document.body.contains(sharedToastHostEl)) {
        return sharedToastHostEl;
    }

    const toastHostDiv = document.createElement('div');
    toastHostDiv.className = 'fs-toast-container';
    toastHostDiv.setAttribute('aria-live', 'polite');
    document.body.appendChild(toastHostDiv);
    sharedToastHostEl = toastHostDiv;
    return toastHostDiv;
}

/**
 * Constructs a fresh native <dialog> shell with header icon, title, body, and
 * footer, replacing any previously open FileSync modal.
 */
function buildModalShell(
    modalTitleText: string,
    modalBodyText: string,
    modalKindTag: 'danger' | 'primary' | 'prompt',
): {
    dialog: HTMLDialogElement;
    body: HTMLDivElement;
    footer: HTMLDivElement;
} {
    if (openModalDialogRef) {
        openModalDialogRef.close();
        openModalDialogRef.remove();
        openModalDialogRef = null;
    }

    const modalDialogEl = document.createElement('dialog');
    modalDialogEl.className = 'fs-modal-dialog';
    modalDialogEl.setAttribute('aria-modal', 'true');

    const modalHeaderDiv = document.createElement('div');
    modalHeaderDiv.className = 'fs-modal-header';

    const iconBadgeSpan = document.createElement('span');
    iconBadgeSpan.className = `fs-modal-icon is-${modalKindTag}`;
    iconBadgeSpan.setAttribute('aria-hidden', 'true');

    // Select a semantic header icon matching the modal intent.
    const iconSvgNode = modalKindTag === 'danger'
        ? createLucideIcon(AlertTriangle, { size: 18 })
        : modalKindTag === 'prompt'
            ? createLucideIcon(Pencil, { size: 18 })
            : createLucideIcon(Info, { size: 18 });
    iconBadgeSpan.appendChild(iconSvgNode);

    const modalTitleHeading = document.createElement('h3');
    modalTitleHeading.className = 'fs-modal-title';
    modalTitleHeading.textContent = modalTitleText;
    modalHeaderDiv.append(iconBadgeSpan, modalTitleHeading);

    const modalBodyDiv = document.createElement('div');
    modalBodyDiv.className = 'fs-modal-body';
    if (modalBodyText) {
        const messageParaEl = document.createElement('p');
        messageParaEl.className = 'fs-modal-message';
        messageParaEl.textContent = modalBodyText;
        modalBodyDiv.appendChild(messageParaEl);
    }

    const modalFooterDiv = document.createElement('div');
    modalFooterDiv.className = 'fs-modal-footer';
    modalDialogEl.append(modalHeaderDiv, modalBodyDiv, modalFooterDiv);
    document.body.appendChild(modalDialogEl);
    openModalDialogRef = modalDialogEl;

    return { dialog: modalDialogEl, body: modalBodyDiv, footer: modalFooterDiv };
}

/**
 * Displays a non-blocking toast banner that auto-dismisses after durationMs
 * (default 4500ms) unless durationMs <= 0.
 */
export function showToast(toastSpecOpts: ToastOptions): void {
    const toastHostDiv = ensureToastHostEl();
    const toastBannerEl = document.createElement('div');
    toastBannerEl.className = `fs-toast fs-toast-${toastSpecOpts.variant ?? 'info'}`;
    toastBannerEl.setAttribute('role', 'status');

    const toastCopyDiv = document.createElement('div');
    toastCopyDiv.className = 'fs-toast-copy';
    if (toastSpecOpts.title) {
        const toastTitleEl = document.createElement('strong');
        toastTitleEl.className = 'fs-toast-title';
        toastTitleEl.textContent = toastSpecOpts.title;
        toastCopyDiv.appendChild(toastTitleEl);
    }

    const toastMsgSpan = document.createElement('span');
    toastMsgSpan.className = 'fs-toast-message';
    toastMsgSpan.textContent = toastSpecOpts.message;
    toastCopyDiv.appendChild(toastMsgSpan);

    const dismissBtnEl = document.createElement('button');
    dismissBtnEl.type = 'button';
    dismissBtnEl.className = 'fs-toast-close';
    dismissBtnEl.setAttribute('aria-label', 'Dismiss notification');
    dismissBtnEl.textContent = '×';

    // Trigger exit CSS transition before detaching the toast node.
    const triggerToastDismiss = () => {
        toastBannerEl.classList.add('is-leaving');
        window.setTimeout(() => toastBannerEl.remove(), 160);
    };
    dismissBtnEl.addEventListener('click', triggerToastDismiss);

    toastBannerEl.append(toastCopyDiv, dismissBtnEl);
    toastHostDiv.appendChild(toastBannerEl);

    const autoHideDelay = toastSpecOpts.durationMs ?? 4500;
    if (autoHideDelay > 0) {
        window.setTimeout(triggerToastDismiss, autoHideDelay);
    }
}

/**
 * Opens a confirmation modal and resolves to true on confirm or false on cancel.
 */
export function showConfirmDialog(confirmSpecOpts: ConfirmDialogOptions): Promise<boolean> {
    const priorFocusTarget = document.activeElement as HTMLElement | null;
    const modalVariantTag = confirmSpecOpts.variant ?? 'primary';
    const { dialog: modalDialogEl, footer: modalFooterDiv } = buildModalShell(
        confirmSpecOpts.title,
        confirmSpecOpts.message,
        modalVariantTag,
    );

    return new Promise(resolveOutcome => {
        let alreadySettled = false;
        const settleDialog = (acceptedFlag: boolean) => {
            if (alreadySettled) return;
            alreadySettled = true;
            modalDialogEl.close();
            modalDialogEl.remove();
            if (openModalDialogRef === modalDialogEl) {
                openModalDialogRef = null;
            }
            priorFocusTarget?.focus?.();
            resolveOutcome(acceptedFlag);
        };

        const cancelBtnEl = document.createElement('button');
        cancelBtnEl.type = 'button';
        cancelBtnEl.className = 'fs-modal-btn fs-modal-btn-cancel';
        cancelBtnEl.textContent = confirmSpecOpts.cancelLabel ?? 'Cancel';
        cancelBtnEl.addEventListener('click', () => settleDialog(false));

        const confirmBtnEl = document.createElement('button');
        confirmBtnEl.type = 'button';
        confirmBtnEl.className = `fs-modal-btn ${modalVariantTag === 'danger' ? 'fs-modal-btn-danger' : 'fs-modal-btn-primary'}`;
        confirmBtnEl.textContent = confirmSpecOpts.confirmLabel ?? 'Confirm';
        confirmBtnEl.addEventListener('click', () => settleDialog(true));

        modalFooterDiv.append(cancelBtnEl, confirmBtnEl);
        modalDialogEl.addEventListener('cancel', domEvent => {
            domEvent.preventDefault();
            settleDialog(false);
        });
        modalDialogEl.addEventListener('click', domEvent => {
            if (domEvent.target === modalDialogEl) settleDialog(false);
        });

        modalDialogEl.showModal();
        // Focus Cancel by default on destructive prompts to prevent accidental clicks.
        if (modalVariantTag === 'danger') {
            cancelBtnEl.focus();
        } else {
            confirmBtnEl.focus();
        }
    });
}

/**
 * Opens an informational alert modal and resolves when acknowledged.
 */
export function showAlertDialog(alertSpecOpts: AlertDialogOptions): Promise<void> {
    const priorFocusTarget = document.activeElement as HTMLElement | null;
    const { dialog: modalDialogEl, footer: modalFooterDiv } = buildModalShell(
        alertSpecOpts.title,
        alertSpecOpts.message,
        'primary',
    );

    return new Promise(resolveAck => {
        let alreadySettled = false;
        const settleAlert = () => {
            if (alreadySettled) return;
            alreadySettled = true;
            modalDialogEl.close();
            modalDialogEl.remove();
            if (openModalDialogRef === modalDialogEl) {
                openModalDialogRef = null;
            }
            priorFocusTarget?.focus?.();
            resolveAck();
        };

        const ackBtnEl = document.createElement('button');
        ackBtnEl.type = 'button';
        ackBtnEl.className = 'fs-modal-btn fs-modal-btn-primary';
        ackBtnEl.textContent = alertSpecOpts.buttonLabel ?? 'OK';
        ackBtnEl.addEventListener('click', settleAlert);

        modalFooterDiv.append(ackBtnEl);
        modalDialogEl.addEventListener('cancel', domEvent => {
            domEvent.preventDefault();
            settleAlert();
        });
        modalDialogEl.addEventListener('click', domEvent => {
            if (domEvent.target === modalDialogEl) settleAlert();
        });

        modalDialogEl.showModal();
        ackBtnEl.focus();
    });
}

/**
 * Opens a text-input prompt modal and resolves with the entered string or null.
 */
export function showPromptDialog(promptSpecOpts: PromptDialogOptions): Promise<string | null> {
    const priorFocusTarget = document.activeElement as HTMLElement | null;
    const { dialog: modalDialogEl, body: modalBodyDiv, footer: modalFooterDiv } = buildModalShell(
        promptSpecOpts.title,
        promptSpecOpts.message ?? '',
        'prompt',
    );

    const textInputEl = document.createElement('input');
    textInputEl.type = 'text';
    textInputEl.className = 'fs-modal-input';
    textInputEl.value = promptSpecOpts.defaultValue ?? '';
    if (promptSpecOpts.placeholder) {
        textInputEl.placeholder = promptSpecOpts.placeholder;
    }
    textInputEl.autocomplete = 'off';
    modalBodyDiv.appendChild(textInputEl);

    return new Promise(resolveText => {
        let alreadySettled = false;
        const settlePrompt = (submittedText: string | null) => {
            if (alreadySettled) return;
            alreadySettled = true;
            modalDialogEl.close();
            modalDialogEl.remove();
            if (openModalDialogRef === modalDialogEl) {
                openModalDialogRef = null;
            }
            priorFocusTarget?.focus?.();
            resolveText(submittedText);
        };

        const cancelBtnEl = document.createElement('button');
        cancelBtnEl.type = 'button';
        cancelBtnEl.className = 'fs-modal-btn fs-modal-btn-cancel';
        cancelBtnEl.textContent = promptSpecOpts.cancelLabel ?? 'Cancel';
        cancelBtnEl.addEventListener('click', () => settlePrompt(null));

        const saveBtnEl = document.createElement('button');
        saveBtnEl.type = 'button';
        saveBtnEl.className = 'fs-modal-btn fs-modal-btn-primary';
        saveBtnEl.textContent = promptSpecOpts.confirmLabel ?? 'Save';
        saveBtnEl.addEventListener('click', () => settlePrompt(textInputEl.value));

        textInputEl.addEventListener('keydown', keyEvent => {
            if (keyEvent.key === 'Enter') {
                keyEvent.preventDefault();
                settlePrompt(textInputEl.value);
            }
        });

        modalFooterDiv.append(cancelBtnEl, saveBtnEl);
        modalDialogEl.addEventListener('cancel', domEvent => {
            domEvent.preventDefault();
            settlePrompt(null);
        });
        modalDialogEl.addEventListener('click', domEvent => {
            if (domEvent.target === modalDialogEl) settlePrompt(null);
        });

        modalDialogEl.showModal();
        textInputEl.focus();
        textInputEl.select();
    });
}
