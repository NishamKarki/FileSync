// Author: Santosh Tripathee
// Archive panel using native HTML <dialog> and Lucide icons.
// Lists files that were deleted, renamed or moved out of Synced Files.
// Each row shows verification status, lock period, and Restore / Delete actions.
// The auto-delete choice is on the Settings page (settings-page.ts).
// The Go side is in archive.go.

import {
    CheckArchive,
    DeleteArchivedFilePermanently,
    GetArchivedFiles,
    GetArchiveSettings,
    RestoreArchivedFile,
} from '../wailsjs/go/main/App';
import { main } from '../wailsjs/go/models';
import { EventsOn } from '../wailsjs/runtime/runtime';
import { Archive, X, createLucideIcon } from './icons';

import './archive-panel.css';

// Check whether the native archive methods are available.
function hasGoBindings(): boolean {
    // Check for Go bindings before requesting archive data.
    return Boolean((window as { go?: unknown }).go);
}

// Check whether this window can receive archive events.
function hasWailsRuntime(): boolean {
    // Check for the desktop event bridge before subscribing.
    return Boolean((window as { runtime?: unknown }).runtime);
}

let archiveButton: HTMLButtonElement | null = null;
let archiveDialog: HTMLDialogElement | null = null;
let lastCheckTime: Date | null = null;

// Called once by main-window.ts, after the main window is on the screen
export function setupArchivePanel() {
    archiveButton = document.querySelector<HTMLButtonElement>('#archive-button');
    archiveButton?.addEventListener('click', () => { void openArchivePanel(); });

    archiveDialog = document.createElement('dialog');
    archiveDialog.id = 'archive-dialog';
    archiveDialog.className = 'archive-dialog';
    archiveDialog.setAttribute('aria-labelledby', 'archive-panel-heading');
    archiveDialog.innerHTML = `
        <div class="archive-panel-shell">
            <div class="archive-panel-title">
                <div class="archive-title-left">
                    <span id="archive-dialog-icon" class="icon-slot-16 archive-title-icon"></span>
                    <div>
                        <h2 id="archive-panel-heading">Archived files</h2>
                        <p id="archive-panel-subtitle"></p>
                    </div>
                </div>
                <button class="archive-close" id="archive-panel-close" type="button" aria-label="Close archive dialog"></button>
            </div>
            <div class="archive-summary">
                <div class="archive-tile"><p>Kept</p><p id="archive-kept-count">0 files</p></div>
                <div class="archive-tile"><p>Verified</p><p id="archive-verified-count" class="archive-good">0</p></div>
                <div class="archive-tile archive-check-tile">
                    <div><p>Last check</p><p id="archive-last-check">Not yet</p></div>
                    <button id="archive-check-button" type="button">Check now</button>
                </div>
            </div>
            <p id="archive-panel-status" role="status"></p>
            <div id="archive-list" class="archive-list"></div>
        </div>`;
    archiveDialog.querySelector('#archive-dialog-icon')?.appendChild(createLucideIcon(Archive, { size: 16 }));
    archiveDialog.querySelector('#archive-panel-close')?.appendChild(createLucideIcon(X, { size: 16 }));
    document.body.appendChild(archiveDialog);

    document.getElementById('archive-panel-close')?.addEventListener('click', closeArchivePanel);
    document.getElementById('archive-check-button')?.addEventListener('click', () => { void runArchiveCheck(); });

    archiveDialog.addEventListener('click', (clickEvent) => {
        // Close the dialog when the user clicks the backdrop.
        if (clickEvent.target === archiveDialog) closeArchivePanel();
    });
    archiveDialog.addEventListener('close', () => {
        archiveButton?.focus();
    });

    if (hasWailsRuntime()) {
        EventsOn('archive-change', () => {
            // Refresh open archive details when an archive event arrives.
            if (archiveDialog?.open) {
                void renderArchiveList();
            } else {
                void refreshArchiveCount();
            }
        });
    }

    if (hasGoBindings()) {
        void refreshArchiveCount();
    }
}

// Open the dialog and read the current archive.
async function openArchivePanel() {
    if (!archiveDialog) return;
    setArchiveStatus('', false);
    // Show the dialog before loading its current contents.
    if (!archiveDialog.open) {
        archiveDialog.showModal();
    }
    document.getElementById('archive-panel-close')?.focus();
    await renderArchiveList();
}

// Close the archive dialog.
function closeArchivePanel() {
    // Close the dialog only while it is open.
    if (archiveDialog?.open) archiveDialog.close();
}

// Preserves the Lucide icon slot and renders an optional count badge
async function refreshArchiveCount() {
    try {
        // Read the archive entries used to calculate the sidebar count.
        const archivedFiles = await GetArchivedFiles();
        updateArchiveButton(archivedFiles.length);
    } catch {
        // Count badge is optional when backend is unavailable
    }
}

// Update the Archive navigation button and its count.
function updateArchiveButton(keptCount: number) {
    if (!archiveButton) return;
    // Create the slot for the Archive icon.
    const iconSlot = document.createElement('span');
    iconSlot.className = 'nav-icon-slot';
    iconSlot.appendChild(createLucideIcon(Archive, { size: 16 }));

    // Create the text label for the Archive navigation item.
    const label = document.createElement('span');
    label.textContent = 'Archive';

    archiveButton.replaceChildren(iconSlot, label);
    // Show the badge only while the archive holds entries.
    if (keptCount > 0) {
        // Add a badge for the number of retained entries.
        const badge = document.createElement('span');
        badge.className = 'archive-count-badge';
        badge.textContent = String(keptCount);
        archiveButton.appendChild(badge);
    }
}

// Show the latest archive result with its error state.
function setArchiveStatus(message: string, isError: boolean) {
    // Find the line that announces results inside the archive dialog.
    const status = document.getElementById('archive-panel-status');
    if (!status) return;
    status.textContent = message;
    status.classList.toggle('archive-status-error', isError);
}

// Loads the archive from Go and draws one row per file
async function renderArchiveList() {
    // Find the section where the archive entries are listed.
    const archiveList = document.getElementById('archive-list');
    if (!archiveList) return;

    if (!hasGoBindings()) {
        updateArchiveButton(0);
        setText('archive-panel-subtitle', 'Deleted files stay here and can be restored any time.');
        setText('archive-kept-count', '0 files');
        setText('archive-verified-count', '0');
        setText('archive-last-check', 'Not yet');
        renderArchiveEmptyState(archiveList);
        return;
    }

    let archivedFiles: main.ArchivedFile[];
    let settings: main.ArchiveSettings;
    try {
        [archivedFiles, settings] = await Promise.all([GetArchivedFiles(), GetArchiveSettings()]);
    } catch (loadError) {
        archiveList.textContent = `Cannot load the archive: ${loadError}`;
        return;
    }
    updateArchiveButton(archivedFiles.length);

    setText('archive-panel-subtitle', settings.autoDeleteDays === 'off'
        ? 'Deleted files stay here and can be restored any time.'
        : `Deleted files stay here for ${settings.autoDeleteDays} days and can be restored any time.`);

    // Count the saved copies that still match their original hash.
    const verifiedCount = archivedFiles.filter(file => file.status === 'ok' && file.matchesOriginal).length;
    setText('archive-kept-count', `${archivedFiles.length} ${archivedFiles.length === 1 ? 'file' : 'files'}`);
    setText('archive-verified-count', String(verifiedCount));
    setText('archive-last-check', lastCheckTime ? formatTime(lastCheckTime) : 'Not yet');

    archiveList.replaceChildren();
    // Show an empty message when there are no archived entries.
    if (archivedFiles.length === 0) {
        renderArchiveEmptyState(archiveList);
        return;
    }
    // Build one row for each archived file or folder.
    for (const archivedFile of archivedFiles) {
        archiveList.appendChild(buildArchiveRow(archivedFile));
    }
}

// Explain when deleted items will appear here.
function renderArchiveEmptyState(archiveList: HTMLElement) {
    // Create the container for the archive placeholder.
    const emptyState = document.createElement('div');
    emptyState.className = 'archive-empty';
    emptyState.append(
        createTextElement('p', 'archive-empty-title', 'Nothing in the archive'),
        createTextElement('p', '', 'Archived files and folders appear here.'),
    );
    archiveList.replaceChildren(emptyState);
}

// One archived file: type chip, name and badge, details, lock line, buttons
function buildArchiveRow(archivedFile: main.ArchivedFile): HTMLElement {
    // Create one row for a retained file or folder.
    const row = document.createElement('div');
    row.className = 'archive-row';

    // Identify folder snapshots without changing the archive record format.
    const isFolder = archivedFile.reason === 'folder deleted';
    // Use a folder marker or a short file extension for the type chip.
    const extension = isFolder ? 'DIR' : archivedFile.fileName.includes('.') ? archivedFile.fileName.split('.').pop()!.slice(0, 4).toUpperCase() : 'FILE';
    // Create the badge that identifies the archived item's type.
    const typeChip = createTextElement('div', 'archive-type', extension);
    if (archivedFile.status !== 'ok') typeChip.classList.add('archive-type-problem');

    // Group the item name, metadata, and retention message.
    const details = document.createElement('div');
    details.className = 'archive-details';
    // Keep the item name and verification badge on the same line.
    const nameLine = document.createElement('div');
    nameLine.className = 'archive-name-line';
    nameLine.append(createTextElement('span', 'archive-name', archivedFile.fileName), buildBadge(archivedFile));

    // Include the original path for an archived folder.
    const reason = isFolder ? `Deleted folder · ${archivedFile.originalPath}` :
        archivedFile.reason === 'deleted' || archivedFile.reason === 'removed by user' ? 'Deleted' : 'Renamed or moved';
    // Show why the item was archived along with its size and date.
    const metaLine = createTextElement('p', 'archive-meta',
        `${reason} · ${formatSize(archivedFile.sizeBytes)} · ${formatTime(new Date(archivedFile.archivedAt))}`);
    // Explain when permanent deletion becomes available.
    const lockLine = createTextElement('p', 'archive-lock', describeLock(archivedFile));
    if (archivedFile.status !== 'ok') lockLine.classList.add('archive-lock-problem');
    details.append(nameLine, metaLine, lockLine);

    // Offer restore for the selected archive item.
    const restoreButton = createTextElement('button', 'archive-primary', 'Restore') as HTMLButtonElement;
    restoreButton.type = 'button';
    // Disable restore when the archive payload cannot be trusted.
    if (archivedFile.status !== 'ok') {
        restoreButton.disabled = true;
        restoreButton.title = 'Copy changed or missing, so restore is blocked';
    }
    restoreButton.addEventListener('click', () => { void restoreFile(archivedFile, restoreButton); });

    // Label the delete action according to the retention lock.
    const deleteButton = createTextElement('button', 'archive-delete', archivedFile.canDeletePermanently ? 'Delete' : 'Locked') as HTMLButtonElement;
    deleteButton.type = 'button';
    // Show the retention lock until permanent deletion is allowed.
    if (!archivedFile.canDeletePermanently) {
        deleteButton.disabled = true;
        deleteButton.title = `Locked until ${new Date(archivedFile.retainUntil).toLocaleDateString()}`;
    }
    deleteButton.addEventListener('click', () => { void deleteFile(archivedFile, deleteButton); });

    // Group the actions at the end of the archive row.
    const actions = document.createElement('div');
    actions.className = 'archive-actions';
    actions.append(restoreButton, deleteButton);

    row.append(typeChip, details, actions);
    return row;
}

// Pick the status badge that describes the saved copy.
function buildBadge(archivedFile: main.ArchivedFile): HTMLElement {
    // Show missing or changed data before checking whether it was verified.
    if (archivedFile.status === 'missing') return createTextElement('span', 'archive-badge archive-badge-bad', 'Missing');
    if (archivedFile.status === 'changed') return createTextElement('span', 'archive-badge archive-badge-warn', 'Changed');
    if (archivedFile.matchesOriginal) return createTextElement('span', 'archive-badge archive-badge-good', 'Verified');
    // Show the Saved badge for a retained copy without a verified hash.
    const savedBadge = createTextElement('span', 'archive-badge archive-badge-info', 'Saved');
    savedBadge.title = archivedFile.reason === 'folder deleted' ? 'Saved from the workspace folder' : 'Saved from the last stored copy';
    return savedBadge;
}

// Describe the item's current retention lock.
function describeLock(archivedFile: main.ArchivedFile): string {
    if (archivedFile.status === 'missing') return 'Archived copy was removed outside FileSync';
    if (archivedFile.status === 'changed') return 'Archived copy was changed outside FileSync, so restore is blocked';
    // Read how many days remain before permanent deletion is allowed.
    const days = archivedFile.daysUntilUnlock;
    // Use the correct singular or plural label for the remaining days.
    const dayText = `${days} ${days === 1 ? 'day' : 'days'}`;
    if (archivedFile.autoDelete) return days > 0 ? `Deletes automatically in ${dayText}` : 'Deletes automatically soon';
    return days > 0 ? `Permanent delete unlocks in ${dayText}` : 'Kept until deleted';
}

// Restore one archived item and refresh the list.
async function restoreFile(archivedFile: main.ArchivedFile, restoreButton: HTMLButtonElement) {
    restoreButton.disabled = true;
    restoreButton.textContent = 'Restoring…';
    try {
        // Ask Go to restore the copy and return the name it saved.
        const restoredName = await RestoreArchivedFile(archivedFile.id);
        setArchiveStatus(`Restored ${restoredName} to Synced Files.`, false);
    } catch (restoreError) {
        setArchiveStatus(`Couldn't restore ${archivedFile.fileName}: ${restoreError}`, true);
    }
    await renderArchiveList();
}

// Ask for confirmation before permanently removing an archive item.
async function deleteFile(archivedFile: main.ArchivedFile, deleteButton: HTMLButtonElement) {
    // Use the first click to show confirmation before requesting deletion.
    if (deleteButton.dataset.confirming !== 'yes') {
        deleteButton.dataset.confirming = 'yes';
        deleteButton.textContent = 'Confirm delete';
        deleteButton.classList.add('archive-delete-confirm');
        return;
    }
    deleteButton.disabled = true;
    try {
        await DeleteArchivedFilePermanently(archivedFile.id);
        setArchiveStatus(`Deleted ${archivedFile.fileName} from the archive. Record kept.`, false);
    } catch (deleteError) {
        setArchiveStatus(`Couldn't delete ${archivedFile.fileName}: ${deleteError}`, true);
    }
    await renderArchiveList();
}

// Run the integrity check and display the results.
async function runArchiveCheck() {
    if (!hasGoBindings()) return;
    // Find the button used to show the check in progress.
    const checkButton = document.querySelector<HTMLButtonElement>('#archive-check-button');
    if (checkButton) {
        checkButton.disabled = true;
        checkButton.textContent = 'Checking…';
    }
    try {
        // Verify the archive copies through the backend.
        const summary = await CheckArchive();
        lastCheckTime = new Date();
        // Combine changed and missing entries in the problem count.
        const problems = summary.changed + summary.missing;
        setArchiveStatus(problems === 0
            ? `Checked ${summary.checked} ${summary.checked === 1 ? 'file' : 'files'}. Everything matches.`
            : `Checked ${summary.checked} files: ${summary.changed} changed, ${summary.missing} missing.`, problems > 0);
    } catch (checkError) {
        setArchiveStatus(`Couldn't check the archive: ${checkError}`, true);
    } finally {
        if (checkButton) {
            checkButton.disabled = false;
            checkButton.textContent = 'Check now';
        }
    }
    await renderArchiveList();
}

// Replace the text for an archive label or statistic.
function setText(elementID: string, text: string) {
    // Look up the label by ID before updating it.
    const element = document.getElementById(elementID);
    if (element) element.textContent = text;
}

// Format the archived copy's size for its metadata line.
function formatSize(sizeBytes: number): string {
    // Keep small items in bytes and use larger units as they grow.
    if (sizeBytes < 1024) return `${sizeBytes} bytes`;
    if (sizeBytes < 1024 * 1024) return `${(sizeBytes / 1024).toFixed(1)} KB`;
    return `${(sizeBytes / (1024 * 1024)).toFixed(1)} MB`;
}

// Format an archive timestamp in the viewing device's locale.
function formatTime(time: Date): string {
    // Return an empty label for an invalid date.
    return Number.isNaN(time.getTime()) ? '' : time.toLocaleString([], { month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' });
}

// Build a plain-text element for use in the archive dialog.
function createTextElement(tagName: string, className: string, text: string): HTMLElement {
    // Create the requested element before filling in its text.
    const element = document.createElement(tagName);
    if (className) element.className = className;
    element.textContent = text;
    return element;
}
