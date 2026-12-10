// Author: Santosh Tripathee

/*
 * Conflict resolution panel controller for FileSync.
 * Presents blocking conflict alerts, side-by-side version comparisons, and
 * three safe resolution actions while keeping unresolved conflicts queued.
 */

import {
    GetConflictDetails,
    GetOpenFileConflicts,
    GetRegisteredDevices,
    GetRegistrationStatus,
    ResolveFileVersionConflict,
} from '../wailsjs/go/main/App';
import { main } from '../wailsjs/go/models';
import { EventsOn } from '../wailsjs/runtime/runtime';
import {
    AlertTriangle,
    ArrowLeftRight,
    Check,
    Copy,
    createLucideIcon,
    Download,
    Laptop,
    ShieldCheck,
    X,
} from './icons';

import './conflict-panel.css';

// Shared references to conflict modal, alert overlay, sidebar trigger, and toast.
let sidebarConflictBtn: HTMLButtonElement | null = null;
let alertOverlayBackdrop: HTMLDivElement | null = null;
let resolutionDialogNode: HTMLDialogElement | null = null;
let outcomeToastNode: HTMLDivElement | null = null;
let toastDismissTimer: number | undefined;

/**
 * Verify that Wails Go backend bindings are mounted on the window object.
 */
const goBindingsAvailable = () => Boolean((window as { go?: unknown }).go);

/**
 * Verify that the Wails runtime event bus is mounted on the window object.
 */
const runtimeEventsAvailable = () => Boolean((window as { runtime?: unknown }).runtime);

// Resolution choices rendered for each conflict with icon, tone, and summary.
const resolutionChoiceCatalog = [
    {
        choice: 'keep-both',
        title: 'Keep both',
        icon: Copy,
        tone: 'green',
        recommended: true,
        describe: (targetFileName: string, remoteDeviceLabel: string) =>
            `This device's version stays. ${remoteDeviceLabel}'s is saved as ${buildConflictCopyName(targetFileName)}`,
    },
    {
        choice: 'keep-mine',
        title: 'Keep mine',
        icon: Laptop,
        tone: 'blue',
        recommended: false,
        describe: (_targetFileName: string, remoteDeviceLabel: string) =>
            `This device's version stays. ${remoteDeviceLabel}'s stays archived`,
    },
    {
        choice: 'use-incoming',
        title: 'Use incoming',
        icon: Download,
        tone: 'amber',
        recommended: false,
        describe: (_targetFileName: string, remoteDeviceLabel: string) =>
            `${remoteDeviceLabel}'s version replaces this one. This one is backed up first`,
    },
] as const;

// Confirmation headings mapped from backend resolution identifiers.
const resolutionToastTitles: Record<string, string> = {
    'keep-both': 'Kept both versions',
    'keep-mine': 'Kept my version',
    'use-incoming': 'Using the other version',
};

/**
 * Build the conflict alert overlay, resolution dialog, and confirmation toast,
 * wire button handlers, and subscribe to backend conflict-detected events.
 */
export function setupConflictPanel() {
    sidebarConflictBtn = document.querySelector<HTMLButtonElement>('#conflicts-button');
    sidebarConflictBtn?.addEventListener('click', () => { void displayConflictDialog(); });

    // Create the blocking alert banner shown when a new conflict arrives.
    alertOverlayBackdrop = document.createElement('div');
    alertOverlayBackdrop.className = 'conflict-backdrop';
    alertOverlayBackdrop.hidden = true;
    alertOverlayBackdrop.innerHTML = [
        '<div class="conflict-banner" role="alertdialog" aria-modal="true" aria-labelledby="conflict-banner-title">',
        '<div id="conflict-banner-icon" class="conflict-banner-icon"></div>',
        '<p class="conflict-banner-title" id="conflict-banner-title">CONFLICT DETECTED</p>',
        '<div class="conflict-banner-actions">',
        '<button id="conflict-take-action" class="conflict-button-danger" type="button">Take action</button>',
        '<button id="conflict-review-later" class="conflict-button-plain" type="button">Review later</button>',
        '</div>',
        '</div>',
    ].join('');
    alertOverlayBackdrop.querySelector('#conflict-banner-icon')?.appendChild(createLucideIcon(ArrowLeftRight, { size: 22 }));
    document.body.appendChild(alertOverlayBackdrop);

    // Create the native dialog hosting the side-by-side version comparison.
    resolutionDialogNode = document.createElement('dialog');
    resolutionDialogNode.id = 'conflict-dialog';
    resolutionDialogNode.className = 'conflict-dialog';
    resolutionDialogNode.setAttribute('aria-labelledby', 'conflict-panel-heading');
    resolutionDialogNode.innerHTML = [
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
    resolutionDialogNode.querySelector('#conflict-dialog-icon')?.appendChild(createLucideIcon(AlertTriangle, { size: 16 }));
    resolutionDialogNode.querySelector('#conflict-panel-close')?.appendChild(createLucideIcon(X, { size: 16 }));
    document.body.appendChild(resolutionDialogNode);

    // Create the confirmation toast shown after resolving a conflict.
    outcomeToastNode = document.createElement('div');
    outcomeToastNode.className = 'conflict-done';
    outcomeToastNode.setAttribute('role', 'status');
    outcomeToastNode.hidden = true;
    document.body.appendChild(outcomeToastNode);

    // Wire banner, close, backdrop click, and focus restoration handlers.
    document.getElementById('conflict-panel-close')?.addEventListener('click', hideConflictDialog);
    document.getElementById('conflict-take-action')?.addEventListener('click', () => {
        hideConflictBanner();
        void displayConflictDialog();
    });
    document.getElementById('conflict-review-later')?.addEventListener('click', hideConflictBanner);
    resolutionDialogNode.addEventListener('click', (backdropClickEvt) => {
        if (backdropClickEvt.target === resolutionDialogNode) hideConflictDialog();
    });
    resolutionDialogNode.addEventListener('close', () => {
        sidebarConflictBtn?.focus();
    });

    // Subscribe to backend conflict notifications and refresh UI accordingly.
    if (runtimeEventsAvailable()) {
        EventsOn('conflict-detected', () => {
            void refreshConflictCount();
            if (resolutionDialogNode?.open) {
                void populateCurrentConflict();
            } else {
                showConflictBanner();
            }
        });
    }

    // Load initial unresolved conflict count when Go bindings are ready.
    if (goBindingsAvailable()) {
        void refreshConflictCount();
    }
}

/**
 * Create a plain-text element with an optional CSS class name.
 */
function createPlainSpan(tagNameValue: string, classTokenStr: string, displayTextStr: string): HTMLElement {
    const createdElNode = document.createElement(tagNameValue);
    if (classTokenStr) createdElNode.className = classTokenStr;
    createdElNode.textContent = displayTextStr;
    return createdElNode;
}

/**
 * Create a button element with plain-text label, CSS class, and click handler.
 */
function createActionButton(
    buttonTextLabel: string,
    buttonClassToken: string,
    clickHandlerFn: () => void,
): HTMLButtonElement {
    const buttonDomNode = document.createElement('button');
    buttonDomNode.type = 'button';
    buttonDomNode.className = buttonClassToken;
    buttonDomNode.textContent = buttonTextLabel;
    buttonDomNode.addEventListener('click', clickHandlerFn);
    return buttonDomNode;
}

/**
 * Format a byte count into bytes, kilobytes, or megabytes.
 */
function formatVersionBytes(byteLengthNum: number): string {
    if (byteLengthNum < 1024) return `${byteLengthNum} bytes`;
    if (byteLengthNum < 1024 * 1024) return `${(byteLengthNum / 1024).toFixed(1)} KB`;
    return `${(byteLengthNum / (1024 * 1024)).toFixed(1)} MB`;
}

/**
 * Convert an ISO timestamp string to local short date-time format.
 */
function formatTimestampIso(isoTimestampStr: string): string {
    const parsedTimeVal = new Date(isoTimestampStr);
    return Number.isNaN(parsedTimeVal.getTime())
        ? isoTimestampStr
        : parsedTimeVal.toLocaleString([], {
            month: 'short',
            day: 'numeric',
            hour: 'numeric',
            minute: '2-digit',
        });
}

/**
 * Build the filename displayed when keeping an incoming copy alongside local edits.
 */
function buildConflictCopyName(sourceFileName: string): string {
    const lastDotIndex = sourceFileName.lastIndexOf('.');
    return lastDotIndex > 0
        ? `${sourceFileName.slice(0, lastDotIndex)} (conflict copy)${sourceFileName.slice(lastDotIndex)}`
        : `${sourceFileName} (conflict copy)`;
}

/**
 * Resolve a peer device ID to its friendly name or a shortened ID fallback.
 */
function resolveDeviceLabel(peerDeviceId: string, deviceNameMap: Map<string, string>): string {
    if (!peerDeviceId) return 'the other device';
    return deviceNameMap.get(peerDeviceId) ?? `Device ${peerDeviceId.slice(0, 8)}`;
}

/**
 * Reveal the conflict alert banner and focus the primary Take action control.
 */
function showConflictBanner() {
    if (alertOverlayBackdrop) alertOverlayBackdrop.hidden = false;
    document.getElementById('conflict-take-action')?.focus();
}

/**
 * Dismiss the conflict alert banner without resolving pending conflicts.
 */
function hideConflictBanner() {
    if (alertOverlayBackdrop) alertOverlayBackdrop.hidden = true;
}

/**
 * Open the native conflict resolution dialog and load the first queued conflict.
 */
async function displayConflictDialog() {
    if (!resolutionDialogNode) return;
    hideConflictBanner();
    if (!resolutionDialogNode.open) {
        resolutionDialogNode.showModal();
    }
    await populateCurrentConflict();
}

/**
 * Close the native conflict resolution dialog if it is open.
 */
function hideConflictDialog() {
    if (resolutionDialogNode?.open) resolutionDialogNode.close();
}

/**
 * Rebuild the sidebar Conflicts button and toggle its numeric warning badge.
 */
function renderConflictBadge(unresolvedTotalNum: number) {
    if (!sidebarConflictBtn) return;

    // Construct icon and label spans before updating the button children.
    const iconWrapperSpan = document.createElement('span');
    iconWrapperSpan.className = 'nav-icon-slot';
    iconWrapperSpan.appendChild(createLucideIcon(AlertTriangle, { size: 16 }));
    const labelTextSpan = document.createElement('span');
    labelTextSpan.textContent = 'Conflicts';

    // Replace children and append the count badge when unresolved conflicts exist.
    sidebarConflictBtn.replaceChildren(iconWrapperSpan, labelTextSpan);
    if (unresolvedTotalNum > 0) {
        sidebarConflictBtn.appendChild(createPlainSpan('span', 'conflict-count-badge', String(unresolvedTotalNum)));
    }
    sidebarConflictBtn.classList.toggle('has-conflicts', unresolvedTotalNum > 0);
}

/**
 * Query open conflicts from Go and synchronize the sidebar warning badge.
 */
async function refreshConflictCount() {
    try {
        const openConflictRows = await GetOpenFileConflicts();
        renderConflictBadge(openConflictRows.length);
    } catch (badgeLoadErr) {
        if (sidebarConflictBtn) sidebarConflictBtn.title = `Cannot load conflicts: ${badgeLoadErr}`;
    }
}

/**
 * Fetch registered peer names with a short timeout so slow coordinator calls
 * never block conflict resolution.
 */
async function fetchPeerLabelMap(): Promise<Map<string, string>> {
    const resolvedNameMap = new Map<string, string>();
    try {
        // Race coordinator lookup against a 1500 ms deadline.
        const lookupTimeoutPromise = new Promise<never>((_, rejectTimeoutFn) => {
            window.setTimeout(() => rejectTimeoutFn(new Error('timed out')), 1500);
        });
        const registeredPeers = await Promise.race([GetRegisteredDevices(), lookupTimeoutPromise]);
        for (const peerEntryItem of registeredPeers) {
            resolvedNameMap.set(peerEntryItem.id, peerEntryItem.name);
        }
    } catch {
        // Fall back to truncated device IDs if lookup stalls or fails.
    }
    return resolvedNameMap;
}

/**
 * Fetch the friendly name configured for the local FileSync node.
 */
async function fetchLocalDeviceName(): Promise<string> {
    try {
        const localRegStatus = await GetRegistrationStatus();
        return localRegStatus.deviceName ?? '';
    } catch {
        return '';
    }
}

/**
 * Build the empty-state view displayed when no unresolved conflicts remain.
 */
function createNoConflictsView(): HTMLElement {
    const emptyContainerNode = document.createElement('div');
    emptyContainerNode.className = 'conflict-empty';
    emptyContainerNode.append(
        createPlainSpan('p', 'conflict-empty-title', 'No conflicts are waiting for a decision.'),
        createPlainSpan('p', '', 'Files modified independently on two devices appear here.'),
        createActionButton('Close', 'conflict-button-plain', hideConflictDialog),
    );
    return emptyContainerNode;
}

/**
 * Build one version comparison card displaying size, timestamp, and preview.
 */
function createVersionCard(
    ownershipRoleStr: 'mine' | 'other',
    cardHeaderLabel: string,
    versionMetadataObj: main.VersionDetails | undefined,
): HTMLElement {
    const cardRootNode = document.createElement('div');
    cardRootNode.className = `conflict-version owner-${ownershipRoleStr}`;
    const cardBodyNode = document.createElement('div');
    cardBodyNode.className = 'conflict-version-body';
    cardBodyNode.appendChild(createPlainSpan('p', 'conflict-version-label', cardHeaderLabel));

    // Render metadata and optional text preview when version details are present.
    if (versionMetadataObj?.found) {
        cardBodyNode.appendChild(
            createPlainSpan(
                'p',
                'conflict-version-meta',
                `${formatVersionBytes(versionMetadataObj.sizeBytes)} · ${formatTimestampIso(versionMetadataObj.modifiedAt)}`,
            ),
        );
        cardBodyNode.appendChild(
            versionMetadataObj.preview
                ? createPlainSpan('pre', 'conflict-preview', versionMetadataObj.preview)
                : createPlainSpan('p', 'conflict-preview conflict-preview-none', 'No preview for this file type'),
        );
    } else {
        cardBodyNode.appendChild(createPlainSpan('p', 'conflict-version-meta', 'Details not available'));
    }

    cardRootNode.appendChild(cardBodyNode);
    return cardRootNode;
}

/**
 * Display a 6-second confirmation toast listing any preserved file paths.
 */
function displayOutcomeToast(toastHeadingText: string, preservedFileList: main.SavedVersion[]) {
    if (!outcomeToastNode) return;

    // Clear previous toast children and build icon + heading elements.
    outcomeToastNode.replaceChildren();
    const toastIconBox = document.createElement('div');
    toastIconBox.className = 'conflict-done-icon';
    toastIconBox.appendChild(createLucideIcon(Check, { size: 15 }));
    const toastCopyBox = document.createElement('div');
    toastCopyBox.className = 'conflict-done-text';
    toastCopyBox.appendChild(createPlainSpan('p', 'conflict-done-title', toastHeadingText));

    // Append each preserved file ownership tag and path when returned by Go.
    if (preservedFileList.length > 0) {
        toastCopyBox.appendChild(createPlainSpan('p', 'conflict-muted conflict-small', 'Saved:'));
        const savedPathGrid = document.createElement('div');
        savedPathGrid.className = 'conflict-saved-list';
        for (const savedEntryItem of preservedFileList) {
            savedPathGrid.append(
                createPlainSpan(
                    'span',
                    `conflict-saved-owner owner-${savedEntryItem.owner}`,
                    savedEntryItem.owner === 'mine' ? 'Mine' : 'Other',
                ),
                createPlainSpan('span', 'conflict-saved-path', savedEntryItem.path),
            );
        }
        toastCopyBox.appendChild(savedPathGrid);
    }

    // Reveal the toast and reset its six-second auto-hide timer.
    outcomeToastNode.append(toastIconBox, toastCopyBox);
    outcomeToastNode.hidden = false;
    window.clearTimeout(toastDismissTimer);
    toastDismissTimer = window.setTimeout(() => {
        if (outcomeToastNode) outcomeToastNode.hidden = true;
    }, 6000);
}

/**
 * Submit the chosen conflict resolution to Go and advance or close the dialog.
 */
async function submitResolutionChoice(
    activeConflictRec: main.ConflictRecord,
    selectedChoiceKey: string,
    choiceGroupElement: HTMLElement,
) {
    // Disable all resolution buttons while the backend applies the decision.
    choiceGroupElement.querySelectorAll('button').forEach((actionButtonEl) => {
        actionButtonEl.disabled = true;
    });

    try {
        // Persist the resolution and notify other views via a custom DOM event.
        const resolutionOutcome = await ResolveFileVersionConflict(activeConflictRec.id, selectedChoiceKey);
        window.dispatchEvent(
            new CustomEvent('filesync:conflict-resolved', {
                detail: { fileId: activeConflictRec.fileId, choice: selectedChoiceKey },
            }),
        );
        displayOutcomeToast(
            resolutionToastTitles[selectedChoiceKey] ?? 'Done',
            resolutionOutcome.saved ?? [],
        );

        // Reload open conflicts and close the dialog if the queue is now empty.
        const remainingConflictList = await GetOpenFileConflicts();
        renderConflictBadge(remainingConflictList.length);
        if (remainingConflictList.length === 0) {
            hideConflictDialog();
        } else {
            await populateCurrentConflict();
        }
    } catch (resolveFailureErr) {
        // Report the error inline and re-enable buttons so the user can retry.
        const inlineStatusEl = document.getElementById('conflict-panel-status');
        if (inlineStatusEl) {
            inlineStatusEl.textContent = `Couldn't finish this choice for ${activeConflictRec.fileId}: ${resolveFailureErr}`;
        }
        choiceGroupElement.querySelectorAll('button').forEach((actionButtonEl) => {
            actionButtonEl.disabled = false;
        });
    }
}

/**
 * Build the complete side-by-side comparison and action view for one conflict.
 */
function createConflictView(
    activeConflictRec: main.ConflictRecord,
    queuedTotalCount: number,
    versionDetailPair: main.ConflictDetails | null,
    deviceNameMap: Map<string, string>,
    localNodeLabel: string,
): HTMLElement {
    const senderDisplayName = resolveDeviceLabel(activeConflictRec.senderDeviceId, deviceNameMap);
    const panelContentRoot = document.createElement('div');

    // Construct the conflict header with icon, filename, and queue position.
    const headerRowNode = document.createElement('div');
    headerRowNode.className = 'conflict-header';
    const headerIconBox = document.createElement('div');
    headerIconBox.className = 'conflict-header-icon';
    headerIconBox.appendChild(createLucideIcon(ArrowLeftRight, { size: 18 }));

    const headerTextGroup = document.createElement('div');
    headerTextGroup.className = 'conflict-header-text';
    const mainTitleNode = createPlainSpan('h2', '', 'A file was changed on 2 devices');
    mainTitleNode.id = 'conflict-panel-heading';
    const fileLabelLine = document.createElement('p');
    fileLabelLine.className = 'conflict-file-line';
    fileLabelLine.append(
        createPlainSpan('span', 'conflict-muted', 'File name: '),
        createPlainSpan('span', 'conflict-file-name', activeConflictRec.fileId),
    );
    headerTextGroup.append(
        mainTitleNode,
        fileLabelLine,
        createPlainSpan('p', 'conflict-muted conflict-small', 'Both versions are safe. Pick which one to keep.'),
    );
    headerRowNode.append(
        headerIconBox,
        headerTextGroup,
        createPlainSpan('span', 'conflict-counter', `1 of ${queuedTotalCount}`),
    );

    // Construct the two-column comparison grid for local and incoming copies.
    const comparisonGridNode = document.createElement('div');
    comparisonGridNode.className = 'conflict-versions';
    comparisonGridNode.append(
        createVersionCard(
            'mine',
            localNodeLabel ? `This device · ${localNodeLabel}` : 'This device',
            versionDetailPair?.mine,
        ),
        createVersionCard('other', `From ${senderDisplayName}`, versionDetailPair?.other),
    );

    // Render each available resolution choice row from the catalog.
    const choicesListNode = document.createElement('div');
    choicesListNode.className = 'conflict-choices';
    for (const choiceSpecItem of resolutionChoiceCatalog) {
        const choiceRowNode = document.createElement('div');
        choiceRowNode.className = 'conflict-choice';
        const choiceIconBox = document.createElement('div');
        choiceIconBox.className = `conflict-choice-icon tone-${choiceSpecItem.tone}`;
        choiceIconBox.appendChild(createLucideIcon(choiceSpecItem.icon, { size: 16 }));

        const choiceCopyBox = document.createElement('div');
        choiceCopyBox.className = 'conflict-choice-text';
        const choiceTitleLine = createPlainSpan('p', 'conflict-choice-title', choiceSpecItem.title);
        if (choiceSpecItem.recommended) {
            choiceTitleLine.appendChild(createPlainSpan('span', 'conflict-recommended', 'Recommended'));
        }
        choiceCopyBox.append(
            choiceTitleLine,
            createPlainSpan(
                'p',
                'conflict-muted conflict-small',
                choiceSpecItem.describe(activeConflictRec.fileId, senderDisplayName),
            ),
        );

        const selectChoiceBtn = createActionButton(
            choiceSpecItem.title,
            choiceSpecItem.recommended ? 'conflict-button-primary' : 'conflict-button-plain',
            () => { void submitResolutionChoice(activeConflictRec, choiceSpecItem.choice, choicesListNode); },
        );
        choiceRowNode.append(choiceIconBox, choiceCopyBox, selectChoiceBtn);
        choicesListNode.appendChild(choiceRowNode);
    }

    // Build the footer reassurance note, detection timestamp, and Decide later button.
    const footerRowNode = document.createElement('div');
    footerRowNode.className = 'conflict-footer';
    const safetyNoticeEl = document.createElement('p');
    safetyNoticeEl.className = 'conflict-muted conflict-small conflict-safe';
    safetyNoticeEl.append(
        createLucideIcon(ShieldCheck, { size: 14 }),
        document.createTextNode(` Nothing is deleted · Detected ${formatTimestampIso(activeConflictRec.detectedAt)}`),
    );
    footerRowNode.append(safetyNoticeEl, createActionButton('Decide later', 'conflict-button-plain', hideConflictDialog));

    // Include the inline status line for reporting failed resolution attempts.
    const inlineStatusLine = document.createElement('p');
    inlineStatusLine.id = 'conflict-panel-status';
    inlineStatusLine.setAttribute('role', 'status');

    panelContentRoot.append(headerRowNode, comparisonGridNode, choicesListNode, inlineStatusLine, footerRowNode);
    return panelContentRoot;
}

/**
 * Load the oldest unresolved conflict and render its comparison in the dialog.
 */
async function populateCurrentConflict() {
    const dialogBodyNode = document.getElementById('conflict-panel-body');
    if (!dialogBodyNode) return;

    // Render the empty placeholder if Go bindings are not mounted.
    if (!goBindingsAvailable()) {
        renderConflictBadge(0);
        dialogBodyNode.replaceChildren(createNoConflictsView());
        return;
    }

    // Fetch all open conflicts and update the sidebar badge count.
    let openConflictRows: main.ConflictRecord[];
    try {
        openConflictRows = await GetOpenFileConflicts();
    } catch (loadFailureErr) {
        dialogBodyNode.textContent = `Cannot load conflicts: ${loadFailureErr}`;
        return;
    }
    renderConflictBadge(openConflictRows.length);
    if (openConflictRows.length === 0) {
        dialogBodyNode.replaceChildren(createNoConflictsView());
        return;
    }

    // Load device names and optional file-version previews for the head conflict.
    const headConflictRec = openConflictRows[0];
    const [deviceNameMap, localNodeLabel] = await Promise.all([
        fetchPeerLabelMap(),
        fetchLocalDeviceName(),
    ]);
    let versionDetailPair: main.ConflictDetails | null = null;
    try {
        versionDetailPair = await GetConflictDetails(headConflictRec.id);
    } catch {
        // Preview metadata is optional; resolution remains functional without it.
    }

    // Render the conflict comparison view and focus the recommended choice.
    dialogBodyNode.replaceChildren(
        createConflictView(headConflictRec, openConflictRows.length, versionDetailPair, deviceNameMap, localNodeLabel),
    );
    dialogBodyNode.querySelector<HTMLButtonElement>('.conflict-button-primary')?.focus();
}
