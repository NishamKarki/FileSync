// Author: Santosh Tripathee

// The conflict panel gives the user both revisions and the available resolution choices.
// After a successful resolution, the workspace can show where the copies were saved.

import { GetConflictDetails, GetOpenFileConflicts, GetRegisteredDevices, GetRegistrationStatus, ResolveFileVersionConflict } from '../wailsjs/go/main/App';
import { main } from '../wailsjs/go/models';
import { EventsOn } from '../wailsjs/runtime/runtime';
import { AlertTriangle, ArrowLeftRight, Check, Copy, Download, Laptop, ShieldCheck, X, createLucideIcon } from './icons';

import './conflict-panel.css';


/*
 * Check whether Wails has mounted the generated Go backend bindings.
 */
const conflictBindingsReady = () => Boolean((window as { go?: unknown }).go);


/*
 * Check whether the Wails runtime is available before registering events.
 */
const conflictRuntimeReady = () => Boolean((window as { runtime?: unknown }).runtime);


/*
 * Define the three conflict-resolution choices displayed to the user.
 * Each choice contains its label, icon, visual tone, and explanation.
 */
const conflictResolutionOptions = [
    {
        choice: 'keep-both', title: 'Keep both', icon: Copy, tone: 'green', recommended: true,
        describe: (workspaceFileName: string, conflictPeerLabel: string) => `This device's version stays. ${conflictPeerLabel}'s is saved as ${conflictCopyFilename(workspaceFileName)}`,
    },
    {
        choice: 'keep-mine', title: 'Keep mine', icon: Laptop, tone: 'blue', recommended: false,
        describe: (_fileName: string, conflictPeerLabel: string) => `This device's version stays. ${conflictPeerLabel}'s stays archived`,
    },
    {
        choice: 'use-incoming', title: 'Use incoming', icon: Download, tone: 'amber', recommended: false,
        describe: (_fileName: string, conflictPeerLabel: string) => `${conflictPeerLabel}'s version replaces this one. This one is backed up first`,
    },
] as const;


/*
 * Headings used by the confirmation notice after a conflict is resolved.
 */
const conflictOutcomeHeadings: Record<string, string> = {
    'keep-both': 'Kept both versions',
    'keep-mine': 'Kept my version',
    'use-incoming': 'Using the other version',
};


/* References to the conflict UI elements created during setup. */
let conflictNavigationButton: HTMLButtonElement | null = null;
let conflictAlertBackdrop: HTMLDivElement | null = null;
let conflictModalDialog: HTMLDialogElement | null = null;
let conflictToastElement: HTMLDivElement | null = null;
let conflictToastTimer: number | undefined;


/*
 * Create the conflict alert banner, native resolution dialog, confirmation
 * notice, and backend event listeners used by the Conflicts interface.
 */
export function setupConflictPanel() {
    conflictNavigationButton = document.querySelector<HTMLButtonElement>('#conflicts-button');
    conflictNavigationButton?.addEventListener('click', () => { void openConflictModal(); });


    /*
     * Create the immediate conflict notification that blocks the workspace
     * until the user chooses Take action or Review later.
     */
    conflictAlertBackdrop = document.createElement('div');
    conflictAlertBackdrop.className = 'conflict-backdrop';
    conflictAlertBackdrop.hidden = true;

    conflictAlertBackdrop.innerHTML = [
        '<div class="conflict-banner" role="alertdialog" aria-modal="true" aria-labelledby="conflict-banner-title">',
        '<div id="conflict-banner-icon" class="conflict-banner-icon"></div>',
        '<p class="conflict-banner-title" id="conflict-banner-title">CONFLICT DETECTED</p>',
        '<div class="conflict-banner-actions">',
        '<button id="conflict-take-action" class="conflict-button-danger" type="button">Take action</button>',
        '<button id="conflict-review-later" class="conflict-button-plain" type="button">Review later</button>',
        '</div>',
        '</div>',
    ].join('');

    conflictAlertBackdrop.querySelector('#conflict-banner-icon')?.appendChild(createLucideIcon(ArrowLeftRight, { size: 22 }));
    // Place the conflict alert backdrop inside the body.
    document.body.appendChild(conflictAlertBackdrop);


    /*
     * Build the main native dialog where local and incoming versions are
     * compared and the user selects how the conflict should be resolved.
     */
    conflictModalDialog = document.createElement('dialog');
    conflictModalDialog.id = 'conflict-dialog';
    conflictModalDialog.className = 'conflict-dialog';
    // Associate the conflict modal dialog with its accessible heading.
    conflictModalDialog.setAttribute('aria-labelledby', 'conflict-panel-heading');

    conflictModalDialog.innerHTML = [
        '<div class="conflict-panel-shell">',
        '<div class="conflict-panel-topbar">',
        '<div class="conflict-panel-heading-group">',
        '<span id="conflict-dialog-icon" class="icon-slot-16"></span>',
        '<span id="conflict-panel-topbar-label">Synchronization Conflicts</span>',
        '</div>',
        '<button id="conflict-panel-close" class="conflict-close-button" type="button" aria-label="Close conflicts dialog"></button>',
        '</div>',
        '<div id="conflict-panel-body" class="conflict-panel-body"></div>',
        '</div>',
    ].join('');

    conflictModalDialog.querySelector('#conflict-dialog-icon')?.appendChild(createLucideIcon(AlertTriangle, { size: 16 }));
    conflictModalDialog.querySelector('#conflict-panel-close')?.appendChild(createLucideIcon(X, { size: 16 }));
    // Place the conflict modal dialog inside the body.
    document.body.appendChild(conflictModalDialog);


    /*
     * Create the small confirmation notice displayed after a conflict choice
     * has been successfully saved.
     */
    conflictToastElement = document.createElement('div');
    conflictToastElement.className = 'conflict-done';
    conflictToastElement.setAttribute('role', 'status');
    // Update the visibility of the conflict toast for the current view.
    conflictToastElement.hidden = true;
    document.body.appendChild(conflictToastElement);


    // Connect the banner and dialog controls.
    document.getElementById('conflict-panel-close')?.addEventListener('click', closeConflictModal);

    document.getElementById('conflict-take-action')?.addEventListener('click', () => {
        dismissAlertBanner();
        void openConflictModal();
    });

    document.getElementById('conflict-review-later')?.addEventListener('click', dismissAlertBanner);


    // Clicking directly on the dialog backdrop closes the conflict window.
    conflictModalDialog.addEventListener('click', (currentWatcherEvent) => {
        if (currentWatcherEvent.target === conflictModalDialog) closeConflictModal();
    });


    // Return keyboard focus to the Conflicts navigation button after closing.
    conflictModalDialog.addEventListener('close', () => {
        conflictNavigationButton?.focus();
    });


    /*
     * React immediately when the Go backend detects a new synchronization
     * conflict. Open dialogs refresh directly; otherwise the alert is shown.
     */
    if (conflictRuntimeReady()) {
        EventsOn('conflict-detected', () => {
            void syncConflictBadge();

            if (conflictModalDialog?.open) {
                // Render the next conflict if one remains in the queue.
                void renderActiveConflict();
            } else {
                revealAlertBanner();
            }
        });
    }


    // Load the initial number of unresolved conflicts when Wails is ready.
    if (conflictBindingsReady()) {
        void syncConflictBadge();
    }
}


/*
 * Show the blocking conflict notification and move keyboard focus to its
 * primary Take action button.
 */
function revealAlertBanner() {
    if (conflictAlertBackdrop) conflictAlertBackdrop.hidden = false;
    document.getElementById('conflict-take-action')?.focus();
}


/*
 * Hide the conflict notification while leaving the unresolved conflict stored
 * for later review.
 */
function dismissAlertBanner() {
    if (conflictAlertBackdrop) conflictAlertBackdrop.hidden = true;
}


/*
 * Open the conflict-resolution dialog and display the oldest unresolved
 * conflict currently waiting for a decision.
 */
async function openConflictModal() {
    if (!conflictModalDialog) return;

    dismissAlertBanner();

    if (!conflictModalDialog.open) {
        conflictModalDialog.showModal();
    }

    await renderActiveConflict();
}


/*
 * Close the native conflict dialog when it is currently open.
 */
function closeConflictModal() {
    if (conflictModalDialog?.open) conflictModalDialog.close();
}


/*
 * Rebuild the Conflicts sidebar button and display the number of unresolved
 * conflicts when one or more are pending.
 */
function setConflictBadge(pendingItemCount: number) {
    if (!conflictNavigationButton) return;

    const conflictIconWrap = document.createElement('span');
    conflictIconWrap.className = 'nav-icon-slot';
    conflictIconWrap.appendChild(createLucideIcon(AlertTriangle, { size: 16 }));

    // Build the conflict label wrap before inserting it into the page.
    const conflictLabelWrap = document.createElement('span');
    conflictLabelWrap.textContent = 'Conflicts';

    // Remove the previous badge before rebuilding the button.
    conflictNavigationButton.replaceChildren(conflictIconWrap, conflictLabelWrap);

    if (pendingItemCount > 0) {
        conflictNavigationButton.appendChild(buildTextEl('span', 'conflict-count-badge', String(pendingItemCount)));
    }

    // The CSS warning appearance is only active while conflicts exist.
    conflictNavigationButton.classList.toggle('has-conflicts', pendingItemCount > 0);
}


/*
 * Request the current conflict list from the backend and synchronize the
 * sidebar badge with the number of unresolved records.
 */
async function syncConflictBadge() {
    try {
        const conflictBadgeList = await GetOpenFileConflicts();
        setConflictBadge(conflictBadgeList.length);

    } catch (currentOperationError) {
        if (conflictNavigationButton) conflictNavigationButton.title = `Cannot load conflicts: ${currentOperationError}`;
    }
}


/*
 * Load the next unresolved conflict and render its local/incoming comparison,
 * metadata, and available resolution choices inside the dialog.
 */
async function renderActiveConflict() {
    const conflictBodyEl = document.getElementById('conflict-panel-body');
    if (!conflictBodyEl) return;


    // Fall back to the empty state when the Wails backend is unavailable.
    if (!conflictBindingsReady()) {
        setConflictBadge(0);
        conflictBodyEl.replaceChildren(buildConflictPlaceholder());
        return;
    }


    /*
     * Fetch all unresolved conflict records so the interface knows both which
     * conflict should be shown first and how many remain in the queue.
     */
    let pendingItemCount: main.ConflictRecord[];

    try {
        pendingItemCount = await GetOpenFileConflicts();

    } catch (currentOperationError) {
        conflictBodyEl.textContent = `Cannot load conflicts: ${currentOperationError}`;
        return;
    }

    setConflictBadge(pendingItemCount.length);


    // Show a simple completion state when no unresolved conflicts remain.
    if (pendingItemCount.length === 0) {
        conflictBodyEl.replaceChildren(buildConflictPlaceholder());
        return;
    }


    /*
     * Resolve readable local/peer names and optional file-version details.
     * The first pending conflict becomes the active conflict shown to the user.
     */
    const activeConflictHead = pendingItemCount[0];

    const [conflictPeerNames, conflictLocalName] = await Promise.all([
        loadPeerNames(),
        loadDeviceName(),
    ]);

    let currentItemDetails: main.ConflictDetails | null = null;

    try {
        currentItemDetails = await GetConflictDetails(activeConflictHead.id);

    } catch {
        // Metadata preview is optional; conflict resolution still works without it.
    }


    conflictBodyEl.replaceChildren(
        buildConflictComparison(
            activeConflictHead,
            pendingItemCount.length,
            currentItemDetails,
            conflictPeerNames,
            conflictLocalName,
        ),
    );


    // Default keyboard focus to Keep both, which is the recommended safe choice.
    conflictBodyEl.querySelector<HTMLButtonElement>('.conflict-button-primary')?.focus();
}


/*
 * Build the message displayed when there are currently no unresolved
 * synchronization conflicts.
 */
function buildConflictPlaceholder(): HTMLElement {
    const conflictEmptyState = document.createElement('div');
    conflictEmptyState.className = 'conflict-empty';

    conflictEmptyState.append(
        buildTextEl('p', 'conflict-empty-title', 'No conflicts are waiting for a decision.'),
        buildTextEl('p', '', 'Files modified independently on two devices appear here.'),
        buildButtonEl('Close', 'conflict-button-plain', closeConflictModal),
    );

    return conflictEmptyState;
}


/*
 * Build the complete comparison interface for one conflict, including local
 * and incoming file information, resolution choices, and conflict metadata.
 */
function buildConflictComparison(
    currentDatabaseRecord: main.ConflictRecord,
    conflictTotalPending: number,
    currentItemDetails: main.ConflictDetails | null,
    conflictPeerNames: Map<string, string>,
    conflictLocalName: string,
): HTMLElement {

    // Convert the sender's device ID into a readable device name when possible.
    const conflictSenderLabel = formatPeerLabel(currentDatabaseRecord.senderDeviceId, conflictPeerNames);
    const workspaceRootDirectory = document.createElement('div');


    /*
     * Build the heading that identifies the conflict, affected filename, and
     * current position in the unresolved-conflict queue.
     */
    const createElementHeader = document.createElement('div');
    createElementHeader.className = 'conflict-header';

    const conflictIconWrap = document.createElement('div');
    conflictIconWrap.className = 'conflict-header-icon';
    conflictIconWrap.appendChild(createLucideIcon(ArrowLeftRight, { size: 18 }));

    // Build the conflict title block before inserting it into the page.
    const conflictTitleBlock = document.createElement('div');
    conflictTitleBlock.className = 'conflict-header-text';

    const textElHeading = buildTextEl('h2', '', 'A file was changed on 2 devices');
    textElHeading.id = 'conflict-panel-heading';

    // Build the conflict file row before inserting it into the page.
    const conflictFileRow = document.createElement('p');
    conflictFileRow.className = 'conflict-file-line';

    conflictFileRow.append(
        buildTextEl('span', 'conflict-muted', 'File name: '),
        buildTextEl('span', 'conflict-file-name', currentDatabaseRecord.fileId),
    );

    // Place the text element heading inside the conflict title block.
    conflictTitleBlock.append(
        textElHeading,
        conflictFileRow,
        buildTextEl(
            'p',
            'conflict-muted conflict-small',
            'Both versions are safe. Pick which one to keep.',
        ),
    );

    // Place the conflict icon wrap inside the header.
    createElementHeader.append(
        conflictIconWrap,
        conflictTitleBlock,
        buildTextEl('span', 'conflict-counter', `1 of ${conflictTotalPending}`),
    );


    /*
     * Display the version stored on this device beside the version received
     * from the other device so the user can compare them before deciding.
     */
    const conflictComparisonGrid = document.createElement('div');
    conflictComparisonGrid.className = 'conflict-versions';

    conflictComparisonGrid.append(
        buildSideCard(
            'mine',
            conflictLocalName ? `This device · ${conflictLocalName}` : 'This device',
            currentItemDetails?.mine,
        ),
        buildSideCard(
            'other',
            `From ${conflictSenderLabel}`,
            currentItemDetails?.other,
        ),
    );


    /*
     * Generate the resolution rows from RESOLUTION_OPTIONS so all choices use
     * the same structure while retaining their different icons and descriptions.
     */
    const conflictActionsList = document.createElement('div');
    conflictActionsList.className = 'conflict-choices';

    for (const conflictComparisonOpt of conflictResolutionOptions) {
        // Build the data row before inserting it into the page.
        const currentDataRow = document.createElement('div');
        currentDataRow.className = 'conflict-choice';

        const createElementBadge = document.createElement('div');
        createElementBadge.className = `conflict-choice-icon tone-${conflictComparisonOpt.tone}`;
        createElementBadge.appendChild(createLucideIcon(conflictComparisonOpt.icon, { size: 16 }));

        const createElementCopy = document.createElement('div');
        createElementCopy.className = 'conflict-choice-text';

        const conflictTitleEl = buildTextEl('p', 'conflict-choice-title', conflictComparisonOpt.title);

        if (conflictComparisonOpt.recommended) {
            conflictTitleEl.appendChild(
                buildTextEl('span', 'conflict-recommended', 'Recommended'),
            );
        }

        // Place the conflict title inside the copy.
        createElementCopy.append(
            conflictTitleEl,
            buildTextEl(
                'p',
                'conflict-muted conflict-small',
                conflictComparisonOpt.describe(currentDatabaseRecord.fileId, conflictSenderLabel),
            ),
        );

        const conflictActionBtn = buildButtonEl(
            conflictComparisonOpt.title,
            conflictComparisonOpt.recommended ? 'conflict-button-primary' : 'conflict-button-plain',
            () => {
                void applyResolutionChoice(currentDatabaseRecord, conflictComparisonOpt.choice, conflictActionsList);
            },
        );

        // Place the badge inside the data row.
        currentDataRow.append(createElementBadge, createElementCopy, conflictActionBtn);
        conflictActionsList.appendChild(currentDataRow);
    }


    /*
     * The footer reassures the user that FileSync preserves data and also
     * records when the conflict was originally detected.
     */
    const createElementFooter = document.createElement('div');
    createElementFooter.className = 'conflict-footer';

    const createElementNote = document.createElement('p');
    createElementNote.className = 'conflict-muted conflict-small conflict-safe';

    createElementNote.append(
        createLucideIcon(ShieldCheck, { size: 14 }),
        document.createTextNode(
            ` Nothing is deleted · Detected ${formatIsoTime(currentDatabaseRecord.detectedAt)}`,
        ),
    );

    createElementFooter.append(
        createElementNote,
        buildButtonEl(
            'Decide later',
            'conflict-button-plain',
            closeConflictModal,
        ),
    );


    /*
     * Resolution errors are written into this live status line without
     * rebuilding the entire dialog.
     */
    const conflictStatusLine = document.createElement('p');
    conflictStatusLine.id = 'conflict-panel-status';
    conflictStatusLine.setAttribute('role', 'status');


    // Place the header inside the workspace root directory.
    workspaceRootDirectory.append(
        createElementHeader,
        conflictComparisonGrid,
        conflictActionsList,
        conflictStatusLine,
        createElementFooter,
    );

    return workspaceRootDirectory;
}


/*
 * Build one side of the version comparison using its size, modification time,
 * and optional text preview when the backend provides those details.
 */
function buildSideCard(
    sideCardSide: 'mine' | 'other',
    sideCardHeading: string,
    sideCardInfo: main.VersionDetails | undefined,
): HTMLElement {

    // Build the card before inserting it into the page.
    const createElementCard = document.createElement('div');
    createElementCard.className = `conflict-version owner-${sideCardSide}`;

    const createElementInner = document.createElement('div');
    createElementInner.className = 'conflict-version-body';

    createElementInner.appendChild(
        buildTextEl('p', 'conflict-version-label', sideCardHeading),
    );


    /*
     * Text files may include a short preview. Binary formats still show their
     * size and modification time but use a No preview message instead.
     */
    if (sideCardInfo?.found) {
        createElementInner.appendChild(
            buildTextEl(
                'p',
                'conflict-version-meta',
                `${formatByteSize(sideCardInfo.sizeBytes)} · ${formatIsoTime(sideCardInfo.modifiedAt)}`,
            ),
        );

        createElementInner.appendChild(
            sideCardInfo.preview
                ? buildTextEl('pre', 'conflict-preview', sideCardInfo.preview)
                : buildTextEl(
                    'p',
                    'conflict-preview conflict-preview-none',
                    'No preview for this file type',
                ),
        );

    } else {
        createElementInner.appendChild(
            buildTextEl(
                'p',
                'conflict-version-meta',
                'Details not available',
            ),
        );
    }


    // Place the inner inside the card.
    createElementCard.appendChild(createElementInner);
    return createElementCard;
}


/*
 * Send the selected conflict decision to the Go backend, update the conflict
 * queue, and display which versions were preserved by the resolution.
 */
async function applyResolutionChoice(
    currentDatabaseRecord: main.ConflictRecord,
    resolutionChoiceChoice: string,
    conflictActionsContainer: HTMLElement,
) {

    // Disable every resolution button while the backend applies the decision.
    conflictActionsContainer.querySelectorAll('button').forEach(resolutionChoiceBtn => {
        resolutionChoiceBtn.disabled = true;
    });


    try {
        const resolutionChoiceOutcome = await ResolveFileVersionConflict(currentDatabaseRecord.id, resolutionChoiceChoice);


        /*
         * Notify the rest of the frontend that a conflict was resolved so
         * file lists and other interested components can refresh themselves.
         */
        window.dispatchEvent(
            new CustomEvent(
                'filesync:conflict-resolved',
                {
                    detail: {
                        fileId: currentDatabaseRecord.fileId,
                        choice: resolutionChoiceChoice,
                    },
                },
            ),
        );


        showConflictToast(
            conflictOutcomeHeadings[resolutionChoiceChoice] ?? 'Done',
            resolutionChoiceOutcome.saved ?? [],
        );


        /*
         * Reload unresolved conflicts after the backend finishes. Close the
         * dialog when the queue is empty; otherwise advance to the next one.
         */
        const resolutionChoiceLeft = await GetOpenFileConflicts();
        setConflictBadge(resolutionChoiceLeft.length);

        if (resolutionChoiceLeft.length === 0) {
            closeConflictModal();
        } else {
            // Render the next conflict if one remains in the queue.
            await renderActiveConflict();
        }

    } catch (currentOperationError) {

        // Keep the current conflict visible if the backend could not save the choice.
        const conflictStatusEl = document.getElementById('conflict-panel-status');

        if (conflictStatusEl) {
            conflictStatusEl.textContent = `Couldn't finish this choice for ${currentDatabaseRecord.fileId}: ${currentOperationError}`;
        }


        // Re-enable the choices so the user can retry after a failed request.
        conflictActionsContainer.querySelectorAll('button').forEach(conflictBtnElement => {
            conflictBtnElement.disabled = false;
        });
    }
}


/*
 * Display a temporary confirmation notice describing the selected resolution
 * and any local/incoming versions that FileSync preserved.
 */
function showConflictToast(
    conflictToastHeading: string,
    conflictToastPreserved: main.SavedVersion[],
) {
    // Exit early when the conflict toast is unavailable.
    if (!conflictToastElement) return;

    conflictToastElement.replaceChildren();


    const conflictIconWrap = document.createElement('div');
    conflictIconWrap.className = 'conflict-done-icon';
    conflictIconWrap.appendChild(createLucideIcon(Check, { size: 15 }));


    // Build the body before inserting it into the page.
    const createElementBody = document.createElement('div');
    createElementBody.className = 'conflict-done-text';

    createElementBody.appendChild(
        buildTextEl('p', 'conflict-done-title', conflictToastHeading),
    );


    /*
     * When the backend preserved one or more versions, show their ownership
     * and exact filesystem paths in the confirmation notice.
     */
    if (conflictToastPreserved.length > 0) {
        createElementBody.appendChild(
            buildTextEl(
                'p',
                'conflict-muted conflict-small',
                'Saved:',
            ),
        );

        // Build the list before inserting it into the page.
        const createElementList = document.createElement('div');
        createElementList.className = 'conflict-saved-list';

        for (const currentListItem of conflictToastPreserved) {
            createElementList.append(
                buildTextEl(
                    'span',
                    `conflict-saved-owner owner-${currentListItem.owner}`,
                    currentListItem.owner === 'mine' ? 'Mine' : 'Other',
                ),
                buildTextEl(
                    'span',
                    'conflict-saved-path',
                    currentListItem.path,
                ),
            );
        }

        // Place the list inside the body.
        createElementBody.appendChild(createElementList);
    }


    conflictToastElement.append(conflictIconWrap, createElementBody);
    conflictToastElement.hidden = false;


    /*
     * Replace any existing timer so repeated resolutions keep the newest
     * confirmation visible for the full six seconds.
     */
    window.clearTimeout(conflictToastTimer);

    conflictToastTimer = window.setTimeout(() => {
        if (conflictToastElement) conflictToastElement.hidden = true;
    }, 6000);
}


/*
 * Build a lookup table from registered device IDs to human-readable names.
 * A short timeout prevents a slow coordinator lookup from blocking the
 * conflict dialog.
 */
async function loadPeerNames(): Promise<Map<string, string>> {
    const peerNamesMap = new Map<string, string>();

    try {
        const peerNamesDeadline = new Promise<never>((_, peerNamesReject) => {
            // Schedule the view update using the configured delay.
            window.setTimeout(
                () => peerNamesReject(new Error('timed out')),
                1500,
            );
        });


        /*
         * Whichever completes first wins: the coordinator response or the
         * timeout. Conflict resolution can still continue if lookup stalls.
         */
        const peerNamesPeers = await Promise.race([
            GetRegisteredDevices(),
            peerNamesDeadline,
        ]);

        // Process each entry in the peer names peers.
        for (const selectedRemotePeer of peerNamesPeers) {
            peerNamesMap.set(selectedRemotePeer.id, selectedRemotePeer.name);
        }

    } catch {
        // Fall back to truncated IDs if coordinator lookup stalls.
    }

    return peerNamesMap;
}


/*
 * Request the friendly name assigned to the local FileSync device.
 */
async function loadDeviceName(): Promise<string> {
    try {
        const deviceNameSt = await GetRegistrationStatus();
        return deviceNameSt.deviceName ?? '';

    } catch {
        return '';
    }
}


/*
 * Convert a peer device ID into a readable label, preferring its registered
 * device name and falling back to a shortened ID.
 */
function formatPeerLabel(
    registeredDeviceID: string,
    peerLabelMap: Map<string, string>,
): string {
    // Exit early when the registered device ID is unavailable.
    if (!registeredDeviceID) return 'the other device';

    return peerLabelMap.get(registeredDeviceID)
        ?? `Device ${registeredDeviceID.slice(0, 8)}`;
}


/*
 * Generate the filename FileSync shows when the incoming version is preserved
 * as a separate conflict copy.
 */
function conflictCopyFilename(workspaceFileName: string): string {
    const conflictDotIdx = workspaceFileName.lastIndexOf('.');

    return conflictDotIdx > 0
        ? `${workspaceFileName.slice(0, conflictDotIdx)} (conflict copy)${workspaceFileName.slice(conflictDotIdx)}`
        : `${workspaceFileName} (conflict copy)`;
}


/*
 * Convert a raw byte count into a compact size used by the version cards.
 */
function formatByteSize(byteSizeBytes: number): string {
    if (byteSizeBytes < 1024) return `${byteSizeBytes} bytes`;
    if (byteSizeBytes < 1024 * 1024) return `${(byteSizeBytes / 1024).toFixed(1)} KB`;
    return `${(byteSizeBytes / (1024 * 1024)).toFixed(1)} MB`;
}


/*
 * Convert an ISO timestamp returned by the backend into the local device
 * date/time format while preserving the original text if parsing fails.
 */
function formatIsoTime(isoTimeIso: string): string {
    const isoTimeParsed = new Date(isoTimeIso);

    return Number.isNaN(isoTimeParsed.getTime())
        ? isoTimeIso
        : isoTimeParsed.toLocaleString([], {
            month: 'short',
            day: 'numeric',
            hour: 'numeric',
            minute: '2-digit',
        });
}


/*
 * Create a standard conflict button and attach its click handler.
 */
function buildButtonEl(
    visibleDisplayLabel: string,
    conflictClassName: string,
    currentEventHandler: () => void,
): HTMLButtonElement {
    // Build the button before inserting it into the page.
    const createElementBtn = document.createElement('button');
    createElementBtn.type = 'button';
    createElementBtn.className = conflictClassName;
    // Display the new button text without interpreting it as markup.
    createElementBtn.textContent = visibleDisplayLabel;
    createElementBtn.addEventListener('click', currentEventHandler);

    return createElementBtn;
}


/*
 * Create a plain-text DOM element with an optional CSS class.
 */
function buildTextEl(
    textElTag: string,
    conflictClassName: string,
    conflictLabelText: string,
): HTMLElement {
    // Build the conflict text before inserting it into the page.
    const conflictTextElement = document.createElement(textElTag);

    if (conflictClassName) conflictTextElement.className = conflictClassName;

    conflictTextElement.textContent = conflictLabelText;
    return conflictTextElement;
}