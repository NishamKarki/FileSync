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
let activeModalElement: HTMLDialogElement | null = null;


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

    // Build the view before inserting it into the page.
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

    const notificationToastElement = document.createElement('div');
    notificationToastElement.className =
        `fs-toast fs-toast-${showToastOptions.variant ?? 'info'}`;
    notificationToastElement.setAttribute('role', 'status');


    // Build the optional title and required notification message.
    const createElementBody = document.createElement('div');
    createElementBody.className = 'fs-toast-copy';

    if (showToastOptions.title) {
        // Build the heading before inserting it into the page.
        const createElementHeading = document.createElement('strong');
        createElementHeading.className = 'fs-toast-title';
        createElementHeading.textContent = showToastOptions.title;
        // Place the heading inside the body.
        createElementBody.appendChild(createElementHeading);
    }

    const notificationMessageElement = document.createElement('span');
    notificationMessageElement.className = 'fs-toast-message';
    // Display the new notification message text without interpreting it as markup.
    notificationMessageElement.textContent = showToastOptions.message;
    createElementBody.appendChild(notificationMessageElement);


    // Every toast includes a manual close control.
    const toastDismissButton = document.createElement('button');
    toastDismissButton.type = 'button';
    toastDismissButton.className = 'fs-toast-close';
    // Set the aria label attribute needed by the toast dismiss button.
    toastDismissButton.setAttribute(
        'aria-label',
        'Dismiss notification',
    );
    // Display the new toast dismiss button text without interpreting it as markup.
    toastDismissButton.textContent = '×';


    /*
     * Apply the leaving style before removing the element so CSS can animate
     * the dismissal instead of making the toast disappear instantly.
     */
    const showToastDismiss = () => {
        notificationToastElement.classList.add('is-leaving');

        window.setTimeout(
            () => notificationToastElement.remove(),
            160,
        );
    };

    // Handle click events from the toast dismiss button.
    toastDismissButton.addEventListener('click', showToastDismiss);


    notificationToastElement.append(createElementBody, toastDismissButton);
    currentViewContainer.appendChild(notificationToastElement);


    /*
     * A positive duration automatically dismisses the notification.
     * Setting durationMs to 0 or a negative value leaves it visible until
     * the user closes it.
     */
    const showToastDuration =
        showToastOptions.durationMs ?? 4500;

    if (showToastDuration > 0) {
        // Schedule the view update using the configured delay.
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
    if (activeModalElement) {
        activeModalElement.close();
        activeModalElement.remove();
        activeModalElement = null;
    }


    // Build the native dialog before inserting it into the page.
    const nativeDialogElement = document.createElement('dialog');
    nativeDialogElement.className = 'fs-modal-dialog';
    nativeDialogElement.setAttribute('aria-modal', 'true');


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

    // Place the dialog icon node inside the dialog icon wrap.
    dialogIconWrap.appendChild(dialogIconNode);


    const modalHeadingElement = document.createElement('h3');
    modalHeadingElement.className = 'fs-modal-title';
    // Display the new modal heading text without interpreting it as markup.
    modalHeadingElement.textContent = dialogShellTitle;

    createElementHeader.append(
        dialogIconWrap,
        modalHeadingElement,
    );


    // The body receives the shared message and any controls added by callers.
    const createElementBody = document.createElement('div');
    createElementBody.className = 'fs-modal-body';

    if (currentStatusMessage) {
        // Build the modal message before inserting it into the page.
        const modalMessageElement = document.createElement('p');
        modalMessageElement.className = 'fs-modal-message';
        modalMessageElement.textContent = currentStatusMessage;

        // Place the modal message inside the body.
        createElementBody.appendChild(modalMessageElement);
    }


    // Action buttons are added to the footer by the specific dialog function.
    const createElementFooter = document.createElement('div');
    createElementFooter.className = 'fs-modal-footer';


    nativeDialogElement.append(
        createElementHeader,
        createElementBody,
        createElementFooter,
    );

    // Place the native dialog inside the body.
    document.body.appendChild(nativeDialogElement);

    activeModalElement = nativeDialogElement;

    return {
        dialog: nativeDialogElement,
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
    const previouslyFocusedElement =
        document.activeElement as HTMLElement | null;

    const confirmDialogVariant =
        confirmDialogOptions.variant ?? 'primary';

    const { dialog: confirmationModalElement, footer: confirmDialogFooter } =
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

            confirmationModalElement.close();
            confirmationModalElement.remove();

            if (activeModalElement === confirmationModalElement) {
                activeModalElement = null;
            }

            // Move keyboard focus to the previously focused.
            previouslyFocusedElement?.focus?.();

            confirmDialogResolve(currentOperationResult);
        };


        // Secondary action returns false.
        const dialogCancelBtn =
            document.createElement('button');

        dialogCancelBtn.type = 'button';
        dialogCancelBtn.className =
            'fs-modal-btn fs-modal-btn-cancel';

        // Display the new dialog cancel button text without interpreting it as markup.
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


        // Place the dialog cancel button inside the confirm dialog footer.
        confirmDialogFooter.append(
            dialogCancelBtn,
            dialogConfirmBtn,
        );


        // Escape behaves the same as selecting Cancel.
        confirmationModalElement.addEventListener(
            'cancel',
            currentBrowserEvent => {
                // Handle this interaction in the workspace before the browser applies its default action.
                currentBrowserEvent.preventDefault();
                confirmDialogFinish(false);
            },
        );


        // Clicking the native dialog backdrop also cancels the action.
        confirmationModalElement.addEventListener(
            'click',
            confirmDialogEvent => {
                if (confirmDialogEvent.target === confirmationModalElement) {
                    confirmDialogFinish(false);
                }
            },
        );


        confirmationModalElement.showModal();


        /*
         * Destructive dialogs initially focus Cancel to reduce accidental
         * confirmation. Normal dialogs focus the primary action.
         */
        if (confirmDialogVariant === 'danger') {
            dialogCancelBtn.focus();
        } else {
            // Move keyboard focus to the dialog confirm button.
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
    const previouslyFocusedElement =
        document.activeElement as HTMLElement | null;

    const { dialog: alertModalElement, footer: alertDialogFooter } =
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

            alertModalElement.close();
            alertModalElement.remove();

            if (activeModalElement === alertModalElement) {
                activeModalElement = null;
            }

            // Move keyboard focus to the previously focused.
            previouslyFocusedElement?.focus?.();

            alertDialogResolve();
        };


        const dialogOkBtn =
            document.createElement('button');

        dialogOkBtn.type = 'button';
        dialogOkBtn.className =
            'fs-modal-btn fs-modal-btn-primary';

        // Display the new dialog ok button text without interpreting it as markup.
        dialogOkBtn.textContent =
            alertDialogOptions.buttonLabel ?? 'OK';

        dialogOkBtn.addEventListener(
            'click',
            alertDialogFinish,
        );


        // Place the dialog ok button inside the alert dialog footer.
        alertDialogFooter.append(dialogOkBtn);


        // Escape and backdrop clicks both dismiss informational alerts.
        alertModalElement.addEventListener(
            'cancel',
            currentBrowserEvent => {
                // Handle this interaction in the workspace before the browser applies its default action.
                currentBrowserEvent.preventDefault();
                alertDialogFinish();
            },
        );

        alertModalElement.addEventListener(
            'click',
            alertDialogEvent => {
                if (alertDialogEvent.target === alertModalElement) {
                    alertDialogFinish();
                }
            },
        );


        alertModalElement.showModal();
        // Move keyboard focus to the dialog ok button.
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
    const previouslyFocusedElement =
        document.activeElement as HTMLElement | null;

    const { dialog: promptModalElement, body: promptDialogBody, footer: promptDialogFooter } =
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

    // Place the form input inside the prompt dialog body.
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

            promptModalElement.close();
            promptModalElement.remove();

            if (activeModalElement === promptModalElement) {
                activeModalElement = null;
            }

            // Move keyboard focus to the previously focused.
            previouslyFocusedElement?.focus?.();

            promptDialogResolve(currentFieldValue);
        };


        const dialogCancelBtn =
            document.createElement('button');

        dialogCancelBtn.type = 'button';
        dialogCancelBtn.className =
            'fs-modal-btn fs-modal-btn-cancel';

        // Display the new dialog cancel button text without interpreting it as markup.
        dialogCancelBtn.textContent =
            promptDialogOptions.cancelLabel ?? 'Cancel';

        dialogCancelBtn.addEventListener(
            'click',
            () => promptDialogFinish(null),
        );


        // Build the dialog confirm button before inserting it into the page.
        const dialogConfirmBtn =
            document.createElement('button');

        dialogConfirmBtn.type = 'button';
        dialogConfirmBtn.className =
            'fs-modal-btn fs-modal-btn-primary';

        // Display the new dialog confirm button text without interpreting it as markup.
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
                    // Handle this interaction in the workspace before the browser applies its default action.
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
        promptModalElement.addEventListener(
            'cancel',
            promptDialogEvent => {
                promptDialogEvent.preventDefault();
                promptDialogFinish(null);
            },
        );

        // Handle click events from the prompt modal.
        promptModalElement.addEventListener(
            'click',
            dialogEventValue => {
                if (dialogEventValue.target === promptModalElement) {
                    promptDialogFinish(null);
                }
            },
        );


        promptModalElement.showModal();


        // Focus and select the existing value so it can be replaced quickly.
        currentFormInput.focus();
        currentFormInput.select();
    });
}