// Author: Santosh Tripathee

/*
 * Archive panel controller for FileSync.
 * Loads retained file and folder entries from the Go backend, displays integrity
 * and retention metadata, and dispatches restore, delete, and verification calls.
 */

import {
    CheckArchiveCopyIntegrity,
    DeleteArchivedFilePermanently,
    GetArchivedFiles,
    GetArchiveSettings,
    RestoreArchivedFile,
} from '../wailsjs/go/main/App';
import { main } from '../wailsjs/go/models';
import { EventsOn } from '../wailsjs/runtime/runtime';
import { Archive, createLucideIcon, X } from './icons';
import { setupInsightsPage } from './insights-page';
import { showConfirmDialog } from './ui-dialog';

import './archive-panel.css';

// Shared DOM references and timestamp state for the active archive session.
let sidebarArchiveButton: HTMLButtonElement | null = null;
let archiveDialogNode: HTMLDialogElement | null = null;
let latestScanTimestamp: Date | null = null;

/**
 * Verify that the Wails Go binding object is mounted on the global window.
 */
const backendBindingsMounted = () => Boolean((window as { go?: unknown }).go);

/**
 * Verify that the Wails runtime event bus is mounted on the global window.
 */
const runtimeBusMounted = () => Boolean((window as { runtime?: unknown }).runtime);

/**
 * Initialize the Archive modal dialog, wire UI listeners, subscribe to backend
 * archive change events, and populate the initial sidebar badge count.
 */
export function setupArchivePanel() {
    // Bind the sidebar trigger and initialize the adjacent Sync Insights page.
    sidebarArchiveButton = document.querySelector<HTMLButtonElement>('#archive-button');
    sidebarArchiveButton?.addEventListener('click', () => { void launchArchiveDialog(); });
    setupInsightsPage();

    // Construct the native dialog element for accessible modal behavior.
    archiveDialogNode = document.createElement('dialog');
    archiveDialogNode.id = 'archive-dialog';
    archiveDialogNode.className = 'archive-dialog';
    archiveDialogNode.setAttribute('aria-labelledby', 'archive-panel-heading');

    // Populate the static shell markup for the header, summary tiles, and list.
    archiveDialogNode.innerHTML = [
        '<div class="archive-panel-shell">',
        '<div class="archive-panel-title">',
        '<div class="archive-title-left">',
        '<span id="archive-dialog-icon" class="icon-slot-16 archive-title-icon"></span>',
        '<div><h2 id="archive-panel-heading">Archived files</h2><p id="archive-panel-subtitle"></p></div>',
        '</div>',
        '<button class="archive-close" id="archive-panel-close" type="button" aria-label="Close archive dialog"></button>',
        '</div>',
        '<div class="archive-summary">',
        '<div class="archive-tile"><p>Kept</p><p id="archive-kept-count">0 files</p></div>',
        '<div class="archive-tile"><p>Verified</p><p id="archive-verified-count" class="archive-good">0</p></div>',
        '<div class="archive-tile archive-check-tile">',
        '<div><p>Last check</p><p id="archive-last-check">Not yet</p></div>',
        '<button id="archive-check-button" type="button">Check now</button>',
        '</div>',
        '</div>',
        '<p id="archive-panel-status" role="status"></p>',
        '<div id="archive-list" class="archive-list"></div>',
        '</div>',
    ].join('');

    // Insert vector icons and attach the dialog to the document body.
    archiveDialogNode.querySelector('#archive-dialog-icon')?.appendChild(createLucideIcon(Archive, { size: 16 }));
    archiveDialogNode.querySelector('#archive-panel-close')?.appendChild(createLucideIcon(X, { size: 16 }));
    document.body.appendChild(archiveDialogNode);

    // Connect close, integrity-check, backdrop-click, and focus-return handlers.
    document.getElementById('archive-panel-close')?.addEventListener('click', dismissArchiveDialog);
    document.getElementById('archive-check-button')?.addEventListener('click', () => { void executeIntegrityScan(); });
    archiveDialogNode.addEventListener('click', (pointerClickEvent) => {
        if (pointerClickEvent.target === archiveDialogNode) dismissArchiveDialog();
    });
    archiveDialogNode.addEventListener('close', () => {
        sidebarArchiveButton?.focus();
    });

    // Refresh either the full modal list or only the badge when archive items change.
    if (runtimeBusMounted()) {
        EventsOn('archive-change', () => {
            if (archiveDialogNode?.open) {
                void populateArchiveEntries();
            } else {
                void syncSidebarCount();
            }
        });
    }

    // Fetch the initial badge count once Go bindings are present.
    if (backendBindingsMounted()) {
        void syncSidebarCount();
    }
}

/**
 * Create a plain-text DOM element with an optional CSS class name.
 */
function createPlainElement(elementTagName: string, styleClassToken: string, visibleTextValue: string): HTMLElement {
    // Allocate the requested tag and apply optional styling class.
    const createdDomNode = document.createElement(elementTagName);
    if (styleClassToken) createdDomNode.className = styleClassToken;
    // Assign textContent directly so filenames are never parsed as HTML.
    createdDomNode.textContent = visibleTextValue;
    return createdDomNode;
}

/**
 * Write text into an Archive element looked up by its DOM ID.
 */
function assignElementLabel(targetElementId: string, labelTextContent: string) {
    const matchedDomNode = document.getElementById(targetElementId);
    if (matchedDomNode) matchedDomNode.textContent = labelTextContent;
}

/**
 * Format a raw byte size into bytes, kilobytes, or megabytes for display.
 */
function formatReadableBytes(rawByteLength: number): string {
    if (rawByteLength < 1024) return `${rawByteLength} bytes`;
    if (rawByteLength < 1024 * 1024) return `${(rawByteLength / 1024).toFixed(1)} KB`;
    return `${(rawByteLength / (1024 * 1024)).toFixed(1)} MB`;
}

/**
 * Format a Date instance into a compact locale date-time string.
 */
function formatShortDate(sourceDateObject: Date): string {
    return Number.isNaN(sourceDateObject.getTime())
        ? ''
        : sourceDateObject.toLocaleString([], {
            month: 'short',
            day: 'numeric',
            hour: 'numeric',
            minute: '2-digit',
        });
}

/**
 * Update the Archive status banner text and error state styling.
 */
function publishArchiveNotice(statusMessageText: string, flagErrorState: boolean) {
    const noticeElementNode = document.getElementById('archive-panel-status');
    if (!noticeElementNode) return;

    // Toggle error appearance alongside the plain-text status announcement.
    noticeElementNode.textContent = statusMessageText;
    noticeElementNode.classList.toggle('archive-status-error', flagErrorState);
}

/**
 * Rebuild the Archive sidebar navigation button with an optional count pill.
 */
function renderSidebarBadge(archivedItemTotal: number) {
    if (!sidebarArchiveButton) return;

    // Construct the icon container and label span for the sidebar button.
    const navIconContainer = document.createElement('span');
    navIconContainer.className = 'nav-icon-slot';
    navIconContainer.appendChild(createLucideIcon(Archive, { size: 16 }));
    const navLabelSpan = document.createElement('span');
    navLabelSpan.textContent = 'Archive';

    // Replace existing button children and append the numeric badge when non-zero.
    sidebarArchiveButton.replaceChildren(navIconContainer, navLabelSpan);
    if (archivedItemTotal > 0) {
        sidebarArchiveButton.appendChild(createPlainElement('span', 'archive-count-badge', String(archivedItemTotal)));
    }
}

/**
 * Query archived entries from Go and refresh the sidebar badge count.
 */
async function syncSidebarCount() {
    try {
        const fetchedArchiveList = await GetArchivedFiles();
        renderSidebarBadge(fetchedArchiveList.length);
    } catch {
        // Ignore transient startup errors before backend bindings finish loading.
    }
}

/**
 * Open the Archive modal dialog, clear prior status notices, and load entries.
 */
async function launchArchiveDialog() {
    if (!archiveDialogNode) return;

    // Reset status banner, open modal if closed, and move focus to close button.
    publishArchiveNotice('', false);
    if (!archiveDialogNode.open) {
        archiveDialogNode.showModal();
    }
    document.getElementById('archive-panel-close')?.focus();

    // Populate summary tiles and archive rows from the backend.
    await populateArchiveEntries();
}

/**
 * Close the Archive modal dialog when it is currently open.
 */
function dismissArchiveDialog() {
    if (archiveDialogNode?.open) archiveDialogNode.close();
}

/**
 * Render the empty-state message when no archived files or folders exist.
 */
function showEmptyNotice(listContainerNode: HTMLElement) {
    const emptyWrapperNode = document.createElement('div');
    emptyWrapperNode.className = 'archive-empty';
    emptyWrapperNode.append(
        createPlainElement('p', 'archive-empty-title', 'Nothing in the archive'),
        createPlainElement('p', '', 'Archived files and folders appear here.'),
    );
    listContainerNode.replaceChildren(emptyWrapperNode);
}

/**
 * Build the status badge element representing integrity and verification state.
 */
function createIntegrityBadge(archiveEntryItem: main.ArchivedFile): HTMLElement {
    switch (archiveEntryItem.status) {
        case 'missing':
            return createPlainElement('span', 'archive-badge archive-badge-bad', 'Missing');
        case 'changed':
            return createPlainElement('span', 'archive-badge archive-badge-warn', 'Changed');
        default: {
            // Verified items match their original checksum; others were copied directly.
            if (archiveEntryItem.matchesOriginal) {
                return createPlainElement('span', 'archive-badge archive-badge-good', 'Verified');
            }
            const savedStatusPill = createPlainElement('span', 'archive-badge archive-badge-info', 'Saved');
            savedStatusPill.title = archiveEntryItem.reason === 'folder deleted'
                ? 'Saved from the workspace folder'
                : 'Saved from the last stored copy';
            return savedStatusPill;
        }
    }
}

/**
 * Build the retention and integrity explanation line for an archive entry.
 */
function buildRetentionText(archiveEntryItem: main.ArchivedFile): string {
    const noticeSegmentList: string[] = [];

    // Prepend any integrity warning detected outside FileSync.
    if (archiveEntryItem.status === 'missing') {
        noticeSegmentList.push('Archived copy was removed outside FileSync');
    } else if (archiveEntryItem.status === 'changed') {
        noticeSegmentList.push('Archived copy was changed outside FileSync, so restore is blocked');
    }

    // Parse the backend retention expiration date and format lock/auto-delete details.
    const parsedExpiryDate = new Date(archiveEntryItem.retainUntil);
    if (!archiveEntryItem.canDeletePermanently && !Number.isNaN(parsedExpiryDate.getTime())) {
        const formattedExpiryStr = parsedExpiryDate.toLocaleDateString([], {
            year: 'numeric',
            month: 'short',
            day: 'numeric',
        });
        noticeSegmentList.push(
            archiveEntryItem.autoDelete
                ? `Auto-delete scheduled for ${formattedExpiryStr}`
                : `Locked until ${formattedExpiryStr}`,
        );
    } else if (!archiveEntryItem.canDeletePermanently) {
        noticeSegmentList.push('Locked');
    } else if (archiveEntryItem.autoDelete) {
        noticeSegmentList.push('Deletes automatically soon');
    }

    return noticeSegmentList.join(' · ') || 'Kept until deleted';
}

/**
 * Construct a single interactive row element for an archived file or folder.
 */
function createArchiveRow(archiveEntryItem: main.ArchivedFile): HTMLElement {
    const rowContainerNode = document.createElement('div');
    rowContainerNode.className = 'archive-row';

    // Derive a short type badge from folder status or the filename extension.
    const entryIsFolder = archiveEntryItem.reason === 'folder deleted';
    const extensionTagText = entryIsFolder
        ? 'DIR'
        : archiveEntryItem.fileName.includes('.')
            ? archiveEntryItem.fileName.split('.').pop()!.slice(0, 4).toUpperCase()
            : 'FILE';
    const typeBadgeElement = createPlainElement('div', 'archive-type', extensionTagText);
    if (archiveEntryItem.status !== 'ok') typeBadgeElement.classList.add('archive-type-problem');

    // Assemble the middle column with filename, status badge, metadata, and lock note.
    const detailsColumnNode = document.createElement('div');
    detailsColumnNode.className = 'archive-details';
    const headlineRowNode = document.createElement('div');
    headlineRowNode.className = 'archive-name-line';
    headlineRowNode.append(
        createPlainElement('span', 'archive-name', archiveEntryItem.fileName),
        createIntegrityBadge(archiveEntryItem),
    );

    // Format a concise archive reason, byte count, and timestamp line.
    const reasonDisplayLabel = entryIsFolder
        ? `Deleted folder · ${archiveEntryItem.originalPath}`
        : (archiveEntryItem.reason === 'deleted' || archiveEntryItem.reason === 'removed by user'
            ? 'Deleted'
            : 'Renamed or moved');
    const metadataLineNode = createPlainElement(
        'p',
        'archive-meta',
        `${reasonDisplayLabel} · ${formatReadableBytes(archiveEntryItem.sizeBytes)} · ${formatShortDate(new Date(archiveEntryItem.archivedAt))}`,
    );
    const retentionLineNode = createPlainElement('p', 'archive-lock', buildRetentionText(archiveEntryItem));
    if (archiveEntryItem.status !== 'ok') retentionLineNode.classList.add('archive-lock-problem');
    detailsColumnNode.append(headlineRowNode, metadataLineNode, retentionLineNode);

    // Build the Restore button and disable it when integrity checks fail.
    const restoreActionBtn = createPlainElement('button', 'archive-primary', 'Restore') as HTMLButtonElement;
    restoreActionBtn.type = 'button';
    if (archiveEntryItem.status !== 'ok') {
        restoreActionBtn.disabled = true;
        restoreActionBtn.title = 'Copy changed or missing, so restore is blocked';
    }
    restoreActionBtn.addEventListener('click', () => {
        void triggerEntryRestore(archiveEntryItem, restoreActionBtn);
    });

    // Build the Delete permanently button gated by backend retention rules.
    const deleteActionBtn = createPlainElement('button', 'archive-delete', 'Delete permanently') as HTMLButtonElement;
    deleteActionBtn.type = 'button';
    deleteActionBtn.disabled = !archiveEntryItem.canDeletePermanently;
    deleteActionBtn.title = retentionLineNode.textContent ?? '';
    deleteActionBtn.addEventListener('click', () => {
        void triggerEntryDeletion(archiveEntryItem, deleteActionBtn);
    });

    // Group action buttons and return the completed row element.
    const actionButtonBar = document.createElement('div');
    actionButtonBar.className = 'archive-actions';
    actionButtonBar.append(restoreActionBtn, deleteActionBtn);
    rowContainerNode.append(typeBadgeElement, detailsColumnNode, actionButtonBar);
    return rowContainerNode;
}

/**
 * Fetch archived records and retention settings from Go and render the modal body.
 */
async function populateArchiveEntries() {
    const listContainerNode = document.getElementById('archive-list');
    if (!listContainerNode) return;

    // Render a safe empty state when Wails Go bindings are not mounted.
    if (!backendBindingsMounted()) {
        renderSidebarBadge(0);
        assignElementLabel('archive-panel-subtitle', 'Deleted files stay here and can be restored any time.');
        assignElementLabel('archive-kept-count', '0 files');
        assignElementLabel('archive-verified-count', '0');
        assignElementLabel('archive-last-check', 'Not yet');
        showEmptyNotice(listContainerNode);
        return;
    }

    // Request archive rows and retention policy concurrently.
    let fetchedArchiveRows: main.ArchivedFile[];
    let fetchedRetentionCfg: main.ArchiveSettings;
    try {
        [fetchedArchiveRows, fetchedRetentionCfg] = await Promise.all([GetArchivedFiles(), GetArchiveSettings()]);
    } catch (backendLoadErr) {
        listContainerNode.textContent = `Cannot load the archive: ${backendLoadErr}`;
        return;
    }

    // Update the sidebar badge and retention policy subtitle.
    renderSidebarBadge(fetchedArchiveRows.length);
    assignElementLabel(
        'archive-panel-subtitle',
        fetchedRetentionCfg.autoDeleteDays === 'off'
            ? 'Deleted files stay here and can be restored any time.'
            : `Deleted files stay here for ${fetchedRetentionCfg.autoDeleteDays} days and can be restored any time.`,
    );

    // Count verified entries and update the three summary tiles.
    const verifiedEntryCount = fetchedArchiveRows.filter(
        (archiveRowItem) => archiveRowItem.status === 'ok' && archiveRowItem.matchesOriginal,
    ).length;
    assignElementLabel('archive-kept-count', `${fetchedArchiveRows.length} ${fetchedArchiveRows.length === 1 ? 'file' : 'files'}`);
    assignElementLabel('archive-verified-count', String(verifiedEntryCount));
    assignElementLabel('archive-last-check', latestScanTimestamp ? formatShortDate(latestScanTimestamp) : 'Not yet');

    // Replace existing rows with either the empty placeholder or rebuilt entries.
    listContainerNode.replaceChildren();
    if (fetchedArchiveRows.length === 0) {
        showEmptyNotice(listContainerNode);
        return;
    }
    for (const archiveRowItem of fetchedArchiveRows) {
        listContainerNode.appendChild(createArchiveRow(archiveRowItem));
    }
}

/**
 * Restore an archived item into Synced Files and refresh the Archive list.
 */
async function triggerEntryRestore(archiveEntryItem: main.ArchivedFile, restoreButtonEl: HTMLButtonElement) {
    // Lock the button to prevent duplicate restore requests.
    restoreButtonEl.disabled = true;
    restoreButtonEl.textContent = 'Restoring…';

    try {
        const restoredTargetPath = await RestoreArchivedFile(archiveEntryItem.id);
        publishArchiveNotice(`Restored ${restoredTargetPath} to Synced Files.`, false);
    } catch (restoreFailureErr) {
        publishArchiveNotice(`Couldn't restore ${archiveEntryItem.fileName}: ${restoreFailureErr}`, true);
    }

    await populateArchiveEntries();
}

/**
 * Prompt for confirmation and permanently delete an archived item via Go.
 */
async function triggerEntryDeletion(archiveEntryItem: main.ArchivedFile, deleteButtonEl: HTMLButtonElement) {
    if (deleteButtonEl.disabled) return;

    // Ask the user to confirm permanent removal from local archive storage.
    const targetNounPhrase = archiveEntryItem.reason === 'folder deleted'
        ? 'This folder and its contents'
        : 'This file';
    const userConfirmedDelete = await showConfirmDialog({
        title: 'Delete permanently?',
        message: `Remove “${archiveEntryItem.fileName}” from the archive on this device? ${targetNounPhrase} can no longer be restored from this archive. Other devices keep their copies.`,
        confirmLabel: 'Delete permanently',
        variant: 'danger',
    });
    if (!userConfirmedDelete) return;

    // Disable the delete button while the backend removes the stored copy.
    deleteButtonEl.disabled = true;
    deleteButtonEl.textContent = 'Deleting…';

    try {
        await DeleteArchivedFilePermanently(archiveEntryItem.id);
        publishArchiveNotice(`Permanently deleted ${archiveEntryItem.fileName} from this device’s archive.`, false);
    } catch (deleteFailureErr) {
        publishArchiveNotice(`Couldn't delete ${archiveEntryItem.fileName}: ${deleteFailureErr}`, true);
    }

    await populateArchiveEntries();
}

/**
 * Run a backend integrity verification across all archived copies and refresh UI.
 */
async function executeIntegrityScan() {
    if (!backendBindingsMounted()) return;

    // Disable the scan trigger button while verification is in progress.
    const scanTriggerBtn = document.querySelector<HTMLButtonElement>('#archive-check-button');
    if (scanTriggerBtn) {
        scanTriggerBtn.disabled = true;
        scanTriggerBtn.textContent = 'Checking…';
    }

    try {
        // Record scan completion time and report changed or missing counts.
        const scanOutcomeSummary = await CheckArchiveCopyIntegrity();
        latestScanTimestamp = new Date();
        const detectedProblemCount = scanOutcomeSummary.changed + scanOutcomeSummary.missing;
        publishArchiveNotice(
            detectedProblemCount === 0
                ? `Checked ${scanOutcomeSummary.checked} ${scanOutcomeSummary.checked === 1 ? 'file' : 'files'}. Everything matches.`
                : `Checked ${scanOutcomeSummary.checked} files: ${scanOutcomeSummary.changed} changed, ${scanOutcomeSummary.missing} missing.`,
            detectedProblemCount > 0,
        );
    } catch (scanFailureErr) {
        publishArchiveNotice(`Couldn't check the archive: ${scanFailureErr}`, true);
    } finally {
        // Restore the Check now button regardless of scan success or failure.
        if (scanTriggerBtn) {
            scanTriggerBtn.disabled = false;
            scanTriggerBtn.textContent = 'Check now';
        }
    }

    await populateArchiveEntries();
}
