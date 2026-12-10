// Reusable native dialogs and notifications give workspace actions consistent feedback.
// Dialog promises settle when the user confirms, cancels, or supplies a value.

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
let dialogActiveDialog: HTMLDialogElement | null = null;


/* Toasts share one container mounted into the document body. */
let dialogToastContainer: HTMLDivElement | null = null;


/*
 * Return the shared toast container, creating and mounting it the first time
 * a notification needs to be displayed.
 */
function ensureToastContainer(): HTMLDivElement {
    if (
        dialogToastContainer &&
        document.body.contains(dialogToastContainer)
    ) {
        return dialogToastContainer;
    }

    const currentViewContainer = document.createElement('div');
    currentViewContainer.className = 'fs-toast-container';

    // Allow assistive technology to announce new notifications politely.
    currentViewContainer.setAttribute('aria-live', 'polite');

    document.body.appendChild(currentViewContainer);
    dialogToastContainer = currentViewContainer;

    return currentViewContainer;
}


/*
 * Display a non-blocking FileSync notification in the shared toast area.
 * Toasts may be dismissed manually and automatically disappear after the
 * configured duration.
 */
export function showToast(showToastOptions: ToastOptions): void {
    const currentViewContainer = ensureToastContainer();

    const createElementToast = document.createElement('div');
    createElementToast.className =
        `fs-toast fs-toast-${showToastOptions.variant ?? 'info'}`;
    createElementToast.setAttribute('role', 'status');


    // Build the optional title and required notification message.
    const createElementBody = document.createElement('div');
    createElementBody.className = 'fs-toast-copy';

    if (showToastOptions.title) {
        const createElementHeading = document.createElement('strong');
        createElementHeading.className = 'fs-toast-title';
        createElementHeading.textContent = showToastOptions.title;
        createElementBody.appendChild(createElementHeading);
    }

    const createElementMsg = document.createElement('span');
    createElementMsg.className = 'fs-toast-message';
    createElementMsg.textContent = showToastOptions.message;
    createElementBody.appendChild(createElementMsg);


    // Every toast includes a manual close control.
    const dialogCloseBtn = document.createElement('button');
    dialogCloseBtn.type = 'button';
    dialogCloseBtn.className = 'fs-toast-close';
    dialogCloseBtn.setAttribute(
        'aria-label',
        'Dismiss notification',
    );
    dialogCloseBtn.textContent = '×';


    /*
     * Apply the leaving style before removing the element so CSS can animate
     * the dismissal instead of making the toast disappear instantly.
     */
    const showToastDismiss = () => {
        createElementToast.classList.add('is-leaving');

        window.setTimeout(
            () => createElementToast.remove(),
            160,
        );
    };

    dialogCloseBtn.addEventListener('click', showToastDismiss);


    createElementToast.append(createElementBody, dialogCloseBtn);
    currentViewContainer.appendChild(createElementToast);


    /*
     * A positive duration automatically dismisses the notification.
     * Setting durationMs to 0 or a negative value leaves it visible until
     * the user closes it.
     */
    const showToastDuration =
        showToastOptions.durationMs ?? 4500;

    if (showToastDuration > 0) {
        window.setTimeout(
            showToastDismiss,
            showToastDuration,
        );
    }
}


/*
 * Build the common structure shared by confirmation, alert, and prompt
 * dialogs. The caller adds the appropriate buttons and any input controls.
 */
function createDialogShell(
    dialogShellTitle: string,
    currentStatusMessage: string,
    dialogShellVariant: 'danger' | 'primary' | 'prompt',
): {
    dialog: HTMLDialogElement;
    body: HTMLDivElement;
    footer: HTMLDivElement;
} {

    /*
     * FileSync only allows one shared modal at a time. Remove an existing
     * dialog before constructing the next one.
     */
    if (dialogActiveDialog) {
        dialogActiveDialog.close();
        dialogActiveDialog.remove();
        dialogActiveDialog = null;
    }


    const createElementDialog = document.createElement('dialog');
    createElementDialog.className = 'fs-modal-dialog';
    createElementDialog.setAttribute('aria-modal', 'true');


    // Header contains a variant-specific icon and the supplied dialog title.
    const createElementHeader = document.createElement('div');
    createElementHeader.className = 'fs-modal-header';

    const dialogIconWrap = document.createElement('span');
    dialogIconWrap.className = `fs-modal-icon is-${dialogShellVariant}`;
    dialogIconWrap.setAttribute('aria-hidden', 'true');


    /*
     * Danger dialogs use a warning icon, prompts use a pencil, and normal
     * informational dialogs use the Info icon.
     */
    const dialogIconNode =
        dialogShellVariant === 'danger'
            ? createLucideIcon(
                AlertTriangle,
                { size: 18 },
            )
            : dialogShellVariant === 'prompt'
                ? createLucideIcon(
                    Pencil,
                    { size: 18 },
                )
                : createLucideIcon(
                    Info,
                    { size: 18 },
                );

    dialogIconWrap.appendChild(dialogIconNode);


    const dialogTitleEl = document.createElement('h3');
    dialogTitleEl.className = 'fs-modal-title';
    dialogTitleEl.textContent = dialogShellTitle;

    createElementHeader.append(
        dialogIconWrap,
        dialogTitleEl,
    );


    // The body receives the shared message and any controls added by callers.
    const createElementBody = document.createElement('div');
    createElementBody.className = 'fs-modal-body';

    if (currentStatusMessage) {
        const dialogMessageEl = document.createElement('p');
        dialogMessageEl.className = 'fs-modal-message';
        dialogMessageEl.textContent = currentStatusMessage;

        createElementBody.appendChild(dialogMessageEl);
    }


    // Action buttons are added to the footer by the specific dialog function.
    const createElementFooter = document.createElement('div');
    createElementFooter.className = 'fs-modal-footer';


    createElementDialog.append(
        createElementHeader,
        createElementBody,
        createElementFooter,
    );

    document.body.appendChild(createElementDialog);

    dialogActiveDialog = createElementDialog;

    return {
        dialog: createElementDialog,
        body: createElementBody,
        footer: createElementFooter,
    };
}


/*
 * Display a custom FileSync confirmation modal instead of window.confirm().
 * The returned Promise resolves to true for confirmation and false when the
 * user cancels, presses Escape, or clicks outside the dialog contents.
 */
export function showConfirmDialog(
    confirmDialogOptions: ConfirmDialogOptions,
): Promise<boolean> {
    const dialogPreviousFocus =
        document.activeElement as HTMLElement | null;

    const confirmDialogVariant =
        confirmDialogOptions.variant ?? 'primary';

    const { dialog: confirmDialogDialog, footer: confirmDialogFooter } =
        createDialogShell(
            confirmDialogOptions.title,
            confirmDialogOptions.message,
            confirmDialogVariant,
        );


    return new Promise(confirmDialogResolve => {
        let confirmDialogSettled = false;


        /*
         * Centralize dialog cleanup so every exit path restores focus and
         * resolves the Promise exactly once.
         */
        const confirmDialogFinish = (currentOperationResult: boolean) => {
            if (confirmDialogSettled) return;

            confirmDialogSettled = true;

            confirmDialogDialog.close();
            confirmDialogDialog.remove();

            if (dialogActiveDialog === confirmDialogDialog) {
                dialogActiveDialog = null;
            }

            dialogPreviousFocus?.focus?.();

            confirmDialogResolve(currentOperationResult);
        };


        // Secondary action returns false.
        const dialogCancelBtn =
            document.createElement('button');

        dialogCancelBtn.type = 'button';
        dialogCancelBtn.className =
            'fs-modal-btn fs-modal-btn-cancel';

        dialogCancelBtn.textContent =
            confirmDialogOptions.cancelLabel ?? 'Cancel';

        dialogCancelBtn.addEventListener(
            'click',
            () => confirmDialogFinish(false),
        );


        // Primary action returns true.
        const dialogConfirmBtn =
            document.createElement('button');

        dialogConfirmBtn.type = 'button';

        dialogConfirmBtn.className =
            `fs-modal-btn ${confirmDialogVariant === 'danger'
                ? 'fs-modal-btn-danger'
                : 'fs-modal-btn-primary'
            }`;

        dialogConfirmBtn.textContent =
            confirmDialogOptions.confirmLabel ?? 'Confirm';

        dialogConfirmBtn.addEventListener(
            'click',
            () => confirmDialogFinish(true),
        );


        confirmDialogFooter.append(
            dialogCancelBtn,
            dialogConfirmBtn,
        );


        // Escape behaves the same as selecting Cancel.
        confirmDialogDialog.addEventListener(
            'cancel',
            currentBrowserEvent => {
                currentBrowserEvent.preventDefault();
                confirmDialogFinish(false);
            },
        );


        // Clicking the native dialog backdrop also cancels the action.
        confirmDialogDialog.addEventListener(
            'click',
            confirmDialogEvent => {
                if (confirmDialogEvent.target === confirmDialogDialog) {
                    confirmDialogFinish(false);
                }
            },
        );


        confirmDialogDialog.showModal();


        /*
         * Destructive dialogs initially focus Cancel to reduce accidental
         * confirmation. Normal dialogs focus the primary action.
         */
        if (confirmDialogVariant === 'danger') {
            dialogCancelBtn.focus();
        } else {
            dialogConfirmBtn.focus();
        }
    });
}


/*
 * Display a custom informational FileSync alert instead of window.alert().
 * The Promise resolves after the user acknowledges or dismisses the dialog.
 */
export function showAlertDialog(
    alertDialogOptions: AlertDialogOptions,
): Promise<void> {
    const dialogPreviousFocus =
        document.activeElement as HTMLElement | null;

    const { dialog: alertDialogDialog, footer: alertDialogFooter } =
        createDialogShell(
            alertDialogOptions.title,
            alertDialogOptions.message,
            'primary',
        );


    return new Promise(alertDialogResolve => {
        let alertDialogSettled = false;


        // Close the dialog, restore previous focus, and resolve only once.
        const alertDialogFinish = () => {
            if (alertDialogSettled) return;

            alertDialogSettled = true;

            alertDialogDialog.close();
            alertDialogDialog.remove();

            if (dialogActiveDialog === alertDialogDialog) {
                dialogActiveDialog = null;
            }

            dialogPreviousFocus?.focus?.();

            alertDialogResolve();
        };


        const dialogOkBtn =
            document.createElement('button');

        dialogOkBtn.type = 'button';
        dialogOkBtn.className =
            'fs-modal-btn fs-modal-btn-primary';

        dialogOkBtn.textContent =
            alertDialogOptions.buttonLabel ?? 'OK';

        dialogOkBtn.addEventListener(
            'click',
            alertDialogFinish,
        );


        alertDialogFooter.append(dialogOkBtn);


        // Escape and backdrop clicks both dismiss informational alerts.
        alertDialogDialog.addEventListener(
            'cancel',
            currentBrowserEvent => {
                currentBrowserEvent.preventDefault();
                alertDialogFinish();
            },
        );

        alertDialogDialog.addEventListener(
            'click',
            alertDialogEvent => {
                if (alertDialogEvent.target === alertDialogDialog) {
                    alertDialogFinish();
                }
            },
        );


        alertDialogDialog.showModal();
        dialogOkBtn.focus();
    });
}


/*
 * Display a custom FileSync text prompt instead of window.prompt().
 * The Promise resolves with the entered text or null when the user cancels.
 */
export function showPromptDialog(
    promptDialogOptions: PromptDialogOptions,
): Promise<string | null> {
    const dialogPreviousFocus =
        document.activeElement as HTMLElement | null;

    const { dialog: promptDialogDialog, body: promptDialogBody, footer: promptDialogFooter } =
        createDialogShell(
            promptDialogOptions.title,
            promptDialogOptions.message ?? '',
            'prompt',
        );


    // Build the text field before the Promise so it can be read on Save.
    const currentFormInput =
        document.createElement('input');

    currentFormInput.type = 'text';
    currentFormInput.className = 'fs-modal-input';
    currentFormInput.value = promptDialogOptions.defaultValue ?? '';

    if (promptDialogOptions.placeholder) {
        currentFormInput.placeholder =
            promptDialogOptions.placeholder;
    }

    currentFormInput.autocomplete = 'off';

    promptDialogBody.appendChild(currentFormInput);


    return new Promise(promptDialogResolve => {
        let promptDialogSettled = false;


        /*
         * All completion paths use the same cleanup logic.
         * A string represents a submitted value while null represents cancel.
         */
        const promptDialogFinish = (
            currentFieldValue: string | null,
        ) => {
            if (promptDialogSettled) return;

            promptDialogSettled = true;

            promptDialogDialog.close();
            promptDialogDialog.remove();

            if (dialogActiveDialog === promptDialogDialog) {
                dialogActiveDialog = null;
            }

            dialogPreviousFocus?.focus?.();

            promptDialogResolve(currentFieldValue);
        };


        const dialogCancelBtn =
            document.createElement('button');

        dialogCancelBtn.type = 'button';
        dialogCancelBtn.className =
            'fs-modal-btn fs-modal-btn-cancel';

        dialogCancelBtn.textContent =
            promptDialogOptions.cancelLabel ?? 'Cancel';

        dialogCancelBtn.addEventListener(
            'click',
            () => promptDialogFinish(null),
        );


        const dialogConfirmBtn =
            document.createElement('button');

        dialogConfirmBtn.type = 'button';
        dialogConfirmBtn.className =
            'fs-modal-btn fs-modal-btn-primary';

        dialogConfirmBtn.textContent =
            promptDialogOptions.confirmLabel ?? 'Save';

        dialogConfirmBtn.addEventListener(
            'click',
            () => promptDialogFinish(currentFormInput.value),
        );


        // Pressing Enter submits the current input value.
        currentFormInput.addEventListener(
            'keydown',
            currentBrowserEvent => {
                if (currentBrowserEvent.key === 'Enter') {
                    currentBrowserEvent.preventDefault();
                    promptDialogFinish(currentFormInput.value);
                }
            },
        );


        promptDialogFooter.append(
            dialogCancelBtn,
            dialogConfirmBtn,
        );


        // Escape and backdrop clicks are treated as prompt cancellation.
        promptDialogDialog.addEventListener(
            'cancel',
            promptDialogEvent => {
                promptDialogEvent.preventDefault();
                promptDialogFinish(null);
            },
        );

        promptDialogDialog.addEventListener(
            'click',
            dialogEventValue => {
                if (dialogEventValue.target === promptDialogDialog) {
                    promptDialogFinish(null);
                }
            },
        );


        promptDialogDialog.showModal();


        // Focus and select the existing value so it can be replaced quickly.
        currentFormInput.focus();
        currentFormInput.select();
    });
}