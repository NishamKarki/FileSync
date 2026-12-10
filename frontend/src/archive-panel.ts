// Author: Santosh Tripathee

// Archive commands fetch the saved file list and report restore and deletion results.
// The dialog refreshes its rows when the backend publishes an archive change.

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


/*
 * Check whether the generated Wails Go bindings are currently available.
 * This prevents frontend code from calling backend methods before Wails
 * has mounted the Go API.
 */
const hasBackendBindings = () => Boolean((window as { go?: unknown }).go);


/*
 * Check whether the Wails runtime is available before registering
 * runtime event listeners.
 */
const archiveRuntimeAvailable = () => Boolean((window as { runtime?: unknown }).runtime);


/* References shared by the archive interface after it has been initialized. */
let sidebarNavigationButton: HTMLButtonElement | null = null;
let archiveModalElement: HTMLDialogElement | null = null;
let lastArchiveCheck: Date | null = null;


/*
 * Build the Archive modal, connect its controls, register backend event
 * listeners, and initialize the Archive count shown in the sidebar.
 */
export function setupArchivePanel() {
    sidebarNavigationButton = document.querySelector<HTMLButtonElement>('#archive-button');
    sidebarNavigationButton?.addEventListener('click', () => { void openArchiveModal(); });

    // Sync Insights adds its sidebar button right under Archive, so start it from here.
    setupInsightsPage();


    /*
     * Build the Archive interface dynamically using a native <dialog>.
     * Native dialog behavior gives the modal Escape-key support and a
     * browser-managed backdrop without requiring a separate overlay.
     */
    archiveModalElement = document.createElement('dialog');
    archiveModalElement.id = 'archive-dialog';
    archiveModalElement.className = 'archive-dialog';
    // Associate the archive modal with its accessible heading.
    archiveModalElement.setAttribute('aria-labelledby', 'archive-panel-heading');

    archiveModalElement.innerHTML = [
        '<div class="archive-panel-shell">',
        '<div class="archive-panel-title">',
        '<div class="archive-title-left">',
        '<span id="archive-dialog-icon" class="icon-slot-16 archive-title-icon"></span>',
        '<div><h2 id="archive-panel-heading">Archived files</h2><p id="archive-panel-subtitle"></p></div>',
        '</div>',
        '<button class="archive-close" id="archive-panel-close" type="button" aria-label="Close archive dialog"></button>',
        '</div>',

        // Summary tiles show archive count, verified copies, and last integrity check.
        '<div class="archive-summary">',
        '<div class="archive-tile"><p>Kept</p><p id="archive-kept-count">0 files</p></div>',
        '<div class="archive-tile"><p>Verified</p><p id="archive-verified-count" class="archive-good">0</p></div>',
        '<div class="archive-tile archive-check-tile">',
        '<div><p>Last check</p><p id="archive-last-check">Not yet</p></div>',
        '<button id="archive-check-button" type="button">Check now</button>',
        '</div>',
        '</div>',

        // Operation messages and individual archived entries are inserted here.
        '<p id="archive-panel-status" role="status"></p>',
        '<div id="archive-list" class="archive-list"></div>',
        '</div>',
    ].join('');


    // Add the shared Lucide icons after the dialog structure has been created.
    archiveModalElement.querySelector('#archive-dialog-icon')?.appendChild(createLucideIcon(Archive, { size: 16 }));
    archiveModalElement.querySelector('#archive-panel-close')?.appendChild(createLucideIcon(X, { size: 16 }));
    document.body.appendChild(archiveModalElement);


    // Connect the visible dialog controls to their actions.
    document.getElementById('archive-panel-close')?.addEventListener('click', closeArchiveModal);
    document.getElementById('archive-check-button')?.addEventListener('click', () => { void runArchiveCheck(); });


    // Clicking directly on the dialog backdrop closes the Archive window.
    archiveModalElement.addEventListener('click', (currentWatcherEvent) => {
        if (currentWatcherEvent.target === archiveModalElement) closeArchiveModal();
    });


    // Return keyboard focus to the sidebar after the modal closes.
    archiveModalElement.addEventListener('close', () => {
        sidebarNavigationButton?.focus();
    });


    /*
     * Listen for archive changes produced by the backend.
     * If the Archive window is open, refresh the complete list.
     * Otherwise only update the sidebar count.
     */
    if (archiveRuntimeAvailable()) {
        EventsOn('archive-change', () => {
            if (archiveModalElement?.open) {
                // Reload the saved rows so the dialog reflects the archive on disk.
                void renderArchiveList();
            } else {
                void refreshArchiveCount();
            }
        });
    }


    // Load the initial Archive count once the backend is ready.
    if (hasBackendBindings()) {
        void refreshArchiveCount();
    }
}


/*
 * Open the native Archive dialog, clear any previous status message,
 * place keyboard focus inside the modal, and load the newest archive data.
 */
async function openArchiveModal() {
    if (!archiveModalElement) return;

    setArchiveStatus('', false);

    if (!archiveModalElement.open) {
        archiveModalElement.showModal();
    }

    document.getElementById('archive-panel-close')?.focus();
    await renderArchiveList();
}


/*
 * Close the Archive dialog when it is currently open.
 */
function closeArchiveModal() {
    if (archiveModalElement?.open) archiveModalElement.close();
}


/*
 * Request the current archive entries from the backend and update the
 * number displayed beside Archive in the navigation sidebar.
 */
async function refreshArchiveCount() {
    try {
        const archiveCountItems = await GetArchivedFiles();
        updateNavBadge(archiveCountItems.length);
    } catch {
        // Optional when backend bindings are not mounted yet.
    }
}


/*
 * Rebuild the Archive navigation button and add a count badge when at
 * least one archived item exists.
 */
function updateNavBadge(navBadgeTotal: number) {
    if (!sidebarNavigationButton) return;

    const archiveIconWrap = document.createElement('span');
    archiveIconWrap.className = 'nav-icon-slot';
    archiveIconWrap.appendChild(createLucideIcon(Archive, { size: 16 }));

    // Build the archive text wrap before inserting it into the page.
    const archiveTextWrap = document.createElement('span');
    archiveTextWrap.textContent = 'Archive';

    // Remove any old count before rebuilding the navigation content.
    sidebarNavigationButton.replaceChildren(archiveIconWrap, archiveTextWrap);

    if (navBadgeTotal > 0) {
        sidebarNavigationButton.appendChild(buildTextNode('span', 'archive-count-badge', String(navBadgeTotal)));
    }
}


/*
 * Display a message inside the Archive modal and switch its appearance
 * between the normal success state and the error state.
 */
function setArchiveStatus(archiveStatusMsg: string, archiveIsErr: boolean) {
    const archiveStatusEl = document.getElementById('archive-panel-status');
    if (!archiveStatusEl) return;

    // Display the new archive status text without interpreting it as markup.
    archiveStatusEl.textContent = archiveStatusMsg;
    archiveStatusEl.classList.toggle('archive-status-error', archiveIsErr);
}


/*
 * Load the current archived files and archive settings from the backend,
 * update the summary information, and rebuild the visible list of entries.
 */
async function renderArchiveList() {
    const archiveListEl = document.getElementById('archive-list');
    if (!archiveListEl) return;


    /*
     * If Wails bindings are not available, reset the Archive interface to a
     * safe empty state instead of attempting backend requests.
     */
    if (!hasBackendBindings()) {
        updateNavBadge(0);
        writeArchiveLabel('archive-panel-subtitle', 'Deleted files stay here and can be restored any time.');
        writeArchiveLabel('archive-kept-count', '0 files');
        writeArchiveLabel('archive-verified-count', '0');
        writeArchiveLabel('archive-last-check', 'Not yet');
        // Render the empty placeholder using the current state.
        renderEmptyPlaceholder(archiveListEl);
        return;
    }


    let archiveListItems: main.ArchivedFile[];
    let activeTLSConfiguration: main.ArchiveSettings;

    /*
     * Fetch the archive entries and retention settings at the same time.
     * Neither request depends on the other, so Promise.all avoids waiting
     * for one request to finish before starting the second.
     */
    try {
        [archiveListItems, activeTLSConfiguration] = await Promise.all([GetArchivedFiles(), GetArchiveSettings()]);
    } catch (currentOperationError) {
        archiveListEl.textContent = `Cannot load the archive: ${currentOperationError}`;
        return;
    }


    updateNavBadge(archiveListItems.length);


    // Explain the current retention setting at the top of the Archive dialog.
    writeArchiveLabel('archive-panel-subtitle', activeTLSConfiguration.autoDeleteDays === 'off'
        ? 'Deleted files stay here and can be restored any time.'
        : `Deleted files stay here for ${activeTLSConfiguration.autoDeleteDays} days and can be restored any time.`);


    /*
     * Only count an entry as verified when the backend reports a healthy
     * status and confirms that its stored contents still match the original.
     */
    const archiveVerifiedTotal = archiveListItems.filter(currentListEntry => currentListEntry.status === 'ok' && currentListEntry.matchesOriginal).length;

    writeArchiveLabel('archive-kept-count', `${archiveListItems.length} ${archiveListItems.length === 1 ? 'file' : 'files'}`);
    writeArchiveLabel('archive-verified-count', String(archiveVerifiedTotal));
    writeArchiveLabel('archive-last-check', lastArchiveCheck ? formatArchiveTimestamp(lastArchiveCheck) : 'Not yet');


    // Clear the previous rows before rendering the latest backend state.
    archiveListEl.replaceChildren();

    if (archiveListItems.length === 0) {
        renderEmptyPlaceholder(archiveListEl);
        return;
    }


    // Convert each backend archive record into one visible row.
    for (const archiveListEntry of archiveListItems) {
        archiveListEl.appendChild(buildArchiveRow(archiveListEntry));
    }
}


/*
 * Display the placeholder shown when FileSync currently has no archived
 * files or folders.
 */
function renderEmptyPlaceholder(currentViewContainer: HTMLElement) {
    const archiveEmptyState = document.createElement('div');
    archiveEmptyState.className = 'archive-empty';

    archiveEmptyState.append(
        buildTextNode('p', 'archive-empty-title', 'Nothing in the archive'),
        buildTextNode('p', '', 'Archived files and folders appear here.'),
    );

    // Replace the previous view contents as a single update.
    currentViewContainer.replaceChildren(archiveEmptyState);
}


/*
 * Build one complete Archive row containing the item type, filename,
 * integrity state, metadata, retention information, and available actions.
 */
function buildArchiveRow(currentListEntry: main.ArchivedFile): HTMLElement {
    const currentDataRow = document.createElement('div');
    currentDataRow.className = 'archive-row';


    /*
     * Folder entries display DIR. Files display up to four characters from
     * their extension, while files without an extension use FILE.
     */
    const isDirectoryEntry = currentListEntry.reason === 'folder deleted';

    const archiveExtTag = isDirectoryEntry
        ? 'DIR'
        : currentListEntry.fileName.includes('.') ? currentListEntry.fileName.split('.').pop()!.slice(0, 4).toUpperCase() : 'FILE';

    const textNodeChip = buildTextNode('div', 'archive-type', archiveExtTag);

    if (currentListEntry.status !== 'ok') textNodeChip.classList.add('archive-type-problem');


    // Build the center section containing the file name and archive metadata.
    const currentItemDetails = document.createElement('div');
    currentItemDetails.className = 'archive-details';

    const archiveTitleRow = document.createElement('div');
    archiveTitleRow.className = 'archive-name-line';
    archiveTitleRow.append(
        buildTextNode('span', 'archive-name', currentListEntry.fileName),
        buildStatusBadge(currentListEntry),
    );


    /*
     * Convert backend archive reasons into shorter descriptions that are more
     * useful to the user. Deleted folders also show their original path.
     */
    const archiveReasonText = isDirectoryEntry
        ? `Deleted folder · ${currentListEntry.originalPath}`
        : (currentListEntry.reason === 'deleted' || currentListEntry.reason === 'removed by user' ? 'Deleted' : 'Renamed or moved');

    const archiveMetaEl = buildTextNode(
        'p',
        'archive-meta',
        `${archiveReasonText} · ${formatByteCount(currentListEntry.sizeBytes)} · ${formatArchiveTimestamp(new Date(currentListEntry.archivedAt))}`,
    );

    const archiveLockEl = buildTextNode('p', 'archive-lock', formatRetentionNotice(currentListEntry));

    if (currentListEntry.status !== 'ok') archiveLockEl.classList.add('archive-lock-problem');

    currentItemDetails.append(archiveTitleRow, archiveMetaEl, archiveLockEl);


    /*
     * Restoration is blocked when the archived copy is missing or has changed.
     * This prevents an untrusted archive payload from being restored into
     * Synced Files.
     */
    const archiveRestoreBtn = buildTextNode('button', 'archive-primary', 'Restore') as HTMLButtonElement;
    archiveRestoreBtn.type = 'button';

    if (currentListEntry.status !== 'ok') {
        // Update whether the archive restore button can accept input.
        archiveRestoreBtn.disabled = true;
        archiveRestoreBtn.title = 'Copy changed or missing, so restore is blocked';
    }

    archiveRestoreBtn.addEventListener('click', () => {
        void restoreSelectedArchive(currentListEntry, archiveRestoreBtn);
    });


    // Keep the delete action visible while the archive protects this copy.
    const archiveDeleteBtn = buildTextNode('button', 'archive-delete', 'Delete permanently') as HTMLButtonElement;
    archiveDeleteBtn.type = 'button';

    /*
     * The backend determines when the minimum retention period has ended.
     * Until then the permanent Delete button remains visible but disabled.
     */
    archiveDeleteBtn.disabled = !currentListEntry.canDeletePermanently;
    archiveDeleteBtn.title = archiveLockEl.textContent ?? '';

    archiveDeleteBtn.addEventListener('click', () => {
        void deleteSelectedArchive(currentListEntry, archiveDeleteBtn);
    });


    // Build the archive button group before inserting it into the page.
    const archiveBtnGroup = document.createElement('div');
    archiveBtnGroup.className = 'archive-actions';
    archiveBtnGroup.append(archiveRestoreBtn, archiveDeleteBtn);

    // Place the text node chip inside the data row.
    currentDataRow.append(textNodeChip, currentItemDetails, archiveBtnGroup);
    return currentDataRow;
}


/*
 * Translate the backend archive status into the colored status badge shown
 * beside each archived filename.
 */
function buildStatusBadge(currentListEntry: main.ArchivedFile): HTMLElement {
    switch (currentListEntry.status) {
        case 'missing':
            return buildTextNode('span', 'archive-badge archive-badge-bad', 'Missing');

        case 'changed':
            return buildTextNode('span', 'archive-badge archive-badge-warn', 'Changed');

        default:
            if (currentListEntry.matchesOriginal) {
                return buildTextNode('span', 'archive-badge archive-badge-good', 'Verified');
            }

            const textNodeBadge = buildTextNode('span', 'archive-badge archive-badge-info', 'Saved');

            textNodeBadge.title = currentListEntry.reason === 'folder deleted'
                ? 'Saved from the workspace folder'
                : 'Saved from the last stored copy';

            return textNodeBadge;
    }
}


/*
 * Build the retention message displayed under each archive entry.
 * The message can include integrity problems, deletion lock dates,
 * or automatic deletion information.
 */
function formatRetentionNotice(currentListEntry: main.ArchivedFile): string {
    const retentionNoticeNotices: string[] = [];

    if (currentListEntry.status === 'missing') {
        retentionNoticeNotices.push('Archived copy was removed outside FileSync');
    }

    if (currentListEntry.status === 'changed') {
        retentionNoticeNotices.push('Archived copy was changed outside FileSync, so restore is blocked');
    }


    // Format the backend retention deadline using the local device date format.
    const retentionNoticeDeadline = new Date(currentListEntry.retainUntil);

    if (!currentListEntry.canDeletePermanently && !Number.isNaN(retentionNoticeDeadline.getTime())) {
        const currentFileDate = retentionNoticeDeadline.toLocaleDateString([], {
            year: 'numeric',
            month: 'short',
            day: 'numeric',
        });

        retentionNoticeNotices.push(
            currentListEntry.autoDelete
                ? `Auto-delete scheduled for ${currentFileDate}`
                : `Locked until ${currentFileDate}`,
        );

    } else if (!currentListEntry.canDeletePermanently) {
        retentionNoticeNotices.push('Locked');

    } else if (currentListEntry.autoDelete) {
        retentionNoticeNotices.push('Deletes automatically soon');
    }


    return retentionNoticeNotices.join(' · ') || 'Kept until deleted';
}


/*
 * Restore one valid archived item through the Go backend and refresh the
 * Archive list after the operation completes.
 */
async function restoreSelectedArchive(currentListEntry: main.ArchivedFile, selectedArchiveBtn: HTMLButtonElement) {
    // Prevent the user from submitting the same restore request more than once.
    selectedArchiveBtn.disabled = true;
    selectedArchiveBtn.textContent = 'Restoring…';

    try {
        const archiveRestoredAs = await RestoreArchivedFile(currentListEntry.id);
        setArchiveStatus(`Restored ${archiveRestoredAs} to Synced Files.`, false);

    } catch (currentOperationError) {
        setArchiveStatus(`Couldn't restore ${currentListEntry.fileName}: ${currentOperationError}`, true);
    }

    await renderArchiveList();
}


/*
 * Confirm and permanently remove an Archive entry after the backend's
 * retention rules allow deletion.
 */
async function deleteSelectedArchive(currentListEntry: main.ArchivedFile, selectedArchiveBtn: HTMLButtonElement) {
    if (selectedArchiveBtn.disabled) return;


    // Explain whether the destructive action affects a file or an entire folder.
    const selectedArchiveDescription = currentListEntry.reason === 'folder deleted'
        ? 'This folder and its contents'
        : 'This file';


    /*
     * Permanent deletion requires an explicit confirmation because the
     * retained copy can no longer be restored from this device afterward.
     */
    const selectedArchiveConfirmed = await showConfirmDialog({
        title: 'Delete permanently?',
        message: `Remove “${currentListEntry.fileName}” from the archive on this device? ${selectedArchiveDescription} can no longer be restored from this archive. Other devices keep their copies.`,
        confirmLabel: 'Delete permanently',
        variant: 'danger',
    });

    if (!selectedArchiveConfirmed) return;


    // Prevent repeat requests while the backend removes the archived copy.
    selectedArchiveBtn.disabled = true;
    selectedArchiveBtn.textContent = 'Deleting…';

    try {
        await DeleteArchivedFilePermanently(currentListEntry.id);

        setArchiveStatus(
            `Permanently deleted ${currentListEntry.fileName} from this device’s archive.`,
            false,
        );

    } catch (currentOperationError) {
        setArchiveStatus(`Couldn't delete ${currentListEntry.fileName}: ${currentOperationError}`, true);
    }

    await renderArchiveList();
}


/*
 * Ask the backend to verify all current archive copies and report how many
 * entries are healthy, changed, or missing.
 */
async function runArchiveCheck() {
    if (!hasBackendBindings()) return;

    const querySelectorBtn = document.querySelector<HTMLButtonElement>('#archive-check-button');

    // Disable the button while the integrity scan is running.
    if (querySelectorBtn) {
        querySelectorBtn.disabled = true;
        querySelectorBtn.textContent = 'Checking…';
    }


    try {
        const currentOperationResult = await CheckArchiveCopyIntegrity();

        lastArchiveCheck = new Date();

        // Both changed and missing copies are treated as archive integrity issues.
        const archiveCheckIssues = currentOperationResult.changed + currentOperationResult.missing;

        setArchiveStatus(
            archiveCheckIssues === 0
                ? `Checked ${currentOperationResult.checked} ${currentOperationResult.checked === 1 ? 'file' : 'files'}. Everything matches.`
                : `Checked ${currentOperationResult.checked} files: ${currentOperationResult.changed} changed, ${currentOperationResult.missing} missing.`,
            archiveCheckIssues > 0,
        );

    } catch (currentOperationError) {
        setArchiveStatus(`Couldn't check the archive: ${currentOperationError}`, true);

    } finally {

        // Restore the control even when the backend check fails.
        if (querySelectorBtn) {
            querySelectorBtn.disabled = false;
            querySelectorBtn.textContent = 'Check now';
        }
    }


    // Integrity checking may change the status badge of existing entries.
    await renderArchiveList();
}


/*
 * Write a plain text value into an Archive interface element by ID.
 */
function writeArchiveLabel(currentRecordID: string, currentFieldValue: string) {
    const archiveLabelEl = document.getElementById(currentRecordID);
    if (archiveLabelEl) archiveLabelEl.textContent = currentFieldValue;
}


/*
 * Convert a byte count into a compact value suitable for the Archive list.
 */
function formatByteCount(byteCountBytes: number): string {
    if (byteCountBytes < 1024) return `${byteCountBytes} bytes`;
    if (byteCountBytes < 1024 * 1024) return `${(byteCountBytes / 1024).toFixed(1)} KB`;
    return `${(byteCountBytes / (1024 * 1024)).toFixed(1)} MB`;
}


/*
 * Convert an archive Date into a short timestamp using the device's locale.
 */
function formatArchiveTimestamp(archiveTimestampDt: Date): string {
    return Number.isNaN(archiveTimestampDt.getTime())
        ? ''
        : archiveTimestampDt.toLocaleString([], {
            month: 'short',
            day: 'numeric',
            hour: 'numeric',
            minute: '2-digit',
        });
}


/*
 * Create a DOM element with an optional CSS class and plain text content.
 * Using textContent keeps filenames and messages from being interpreted
 * as HTML markup.
 */
function buildTextNode(textNodeTag: string, archiveClassName: string, archiveLabelText: string): HTMLElement {
    const archiveTextElement = document.createElement(textNodeTag);

    if (archiveClassName) archiveTextElement.className = archiveClassName;

    // Display the new archive text text without interpreting it as markup.
    archiveTextElement.textContent = archiveLabelText;
    return archiveTextElement;
}