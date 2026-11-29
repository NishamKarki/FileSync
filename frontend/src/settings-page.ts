// Author: Santosh Tripathee
// Settings page in the Windows Settings layout: back arrow and "Settings" header.
// Rabindra Neupane added local sync, storage, security, and desktop preference controls.

import {
    CleanStaleTransferStaging, ClearCoordinatorCredentials, ExportPerformanceReport,
    GetArchiveSettings, GetDesktopPreferences, GetRegistrationStatus, GetStorageHealth,
    GetSyncPreferences, OpenStorageLocation, SaveArchiveSettings, SaveDesktopPreferences,
    SaveSyncPreferences, SetDeviceName,
} from '../wailsjs/go/main/App';
import {
    Archive, ArrowLeft, Clock, Download, FolderSync, Lock, Settings, ShieldCheck,
    SlidersHorizontal, createLucideIcon,
} from './icons';
import './settings-page.css';

function hasGoBindings(): boolean { return Boolean((window as { go?: unknown }).go); }

const autoDeleteChoices = [
    { value: 'off', label: 'Off' }, { value: '15', label: '15 days' },
    { value: '30', label: '30 days' }, { value: '45', label: '45 days' },
];
const chunkSizeChoices = [
    { value: 4096, label: '4 KiB — more precise edits' },
    { value: 16384, label: '16 KiB — recommended' },
    { value: 65536, label: '64 KiB — faster large files' },
    { value: 262144, label: '256 KiB — large files only' },
];
const settingsGroups = [
    { id: 'sync', title: 'Sync defaults', icon: SlidersHorizontal, render: renderSyncPage },
    { id: 'storage', title: 'Storage & cache', icon: FolderSync, render: renderStoragePage },
    { id: 'desktop', title: 'Desktop behavior', icon: Settings, render: renderDesktopPage },
    { id: 'security', title: 'Security', icon: ShieldCheck, render: renderSecurityPage },
    { id: 'reports', title: 'Performance reports', icon: Download, render: renderReportsPage },
    { id: 'archive', title: 'Archive', icon: Archive, render: renderArchivePage },
];
let settingsButton: HTMLButtonElement | null = null;
let settingsPage: HTMLDivElement | null = null;
let selectedGroupID = settingsGroups[0].id;
let savedTimer: number | undefined;

// setupSettingsPage adds the settings overlay after the main desktop shell exists.
export function setupSettingsPage() {
    settingsButton = document.querySelector<HTMLButtonElement>('#settings-button');
    settingsButton?.addEventListener('click', openSettingsPage);
    settingsPage = document.createElement('div');
    settingsPage.id = 'settings-page';
    settingsPage.className = 'settings-page';
    settingsPage.hidden = true;
    settingsPage.innerHTML = '<header class="settings-top"><button id="settings-back" class="settings-back" type="button" aria-label="Back to workspace"></button><span>Settings</span></header><div class="settings-body"><nav id="settings-nav" class="settings-nav" aria-label="Settings groups"></nav><main id="settings-content" class="settings-content"></main></div>';
    settingsPage.querySelector('#settings-back')?.appendChild(createLucideIcon(ArrowLeft, { size: 16 }));
    document.body.appendChild(settingsPage);
    document.getElementById('settings-back')?.addEventListener('click', closeSettingsPage);
    document.addEventListener('keydown', (keyEvent) => {
        if (keyEvent.key === 'Escape' && settingsPage && !settingsPage.hidden) closeSettingsPage();
    });
}

// openSettingsPage shows the last selected preference group.
function openSettingsPage() {
    if (!settingsPage) return;
    settingsPage.hidden = false;
    renderNav();
    void showGroup(selectedGroupID);
    document.getElementById('settings-back')?.focus();
}

// closeSettingsPage returns keyboard focus to the main Settings button.
function closeSettingsPage() { if (settingsPage) settingsPage.hidden = true; settingsButton?.focus(); }

// renderNav draws the compact list of settings groups.
function renderNav() {
    const nav = document.getElementById('settings-nav');
    if (!nav) return;
    nav.replaceChildren();
    for (const group of settingsGroups) {
        const item = document.createElement('button');
        item.type = 'button'; item.className = 'settings-nav-item';
        item.classList.toggle('selected', group.id === selectedGroupID);
        const iconWrap = document.createElement('span'); iconWrap.className = 'settings-icon';
        iconWrap.appendChild(createLucideIcon(group.icon, { size: 16 }));
        const label = document.createElement('span'); label.textContent = group.title;
        item.append(iconWrap, label);
        item.addEventListener('click', () => { selectedGroupID = group.id; renderNav(); void showGroup(group.id); });
        nav.appendChild(item);
    }
}

// showGroup replaces the right pane with the selected group controls.
async function showGroup(groupID: string) {
    const content = document.getElementById('settings-content');
    const group = settingsGroups.find(settingsGroup => settingsGroup.id === groupID);
    if (!content || !group) return;
    content.replaceChildren();
    const heading = document.createElement('h1'); heading.textContent = group.title;
    content.appendChild(heading);
    await group.render(content);
}

// renderSyncPage exposes safe transfer defaults stored on this device.
async function renderSyncPage(content: HTMLElement) {
    const row = createSettingsRow(SlidersHorizontal, 'Transfer defaults', 'Apply these choices to new manual and automatic syncs.');
    row.classList.add('settings-row-stack');
    row.querySelector('.settings-row-text')?.insertAdjacentHTML('beforeend', `<div class="settings-inline-controls"><label>Chunk size <select id="sync-chunk-size">${chunkSizeChoices.map(choice => `<option value="${choice.value}">${choice.label}</option>`).join('')}</select></label><label>Retry attempts <select id="sync-retry-attempts">${[1, 2, 3, 4, 5].map(attempt => `<option value="${attempt}">${attempt}</option>`).join('')}</select></label><label class="settings-toggle"><input id="sync-auto-enabled" type="checkbox"> <span>Automatically sync file changes when a destination is selected</span></label></div><div class="settings-row-actions"><button id="save-sync-defaults" class="settings-action" type="button">Save sync defaults</button><span id="sync-defaults-note" class="settings-saved" role="status"></span></div>`);
    content.appendChild(row);
    const chunkSelect = row.querySelector<HTMLSelectElement>('#sync-chunk-size');
    const retrySelect = row.querySelector<HTMLSelectElement>('#sync-retry-attempts');
    const autoInput = row.querySelector<HTMLInputElement>('#sync-auto-enabled');
    if (!hasGoBindings()) return;
    try {
        const preferences = await GetSyncPreferences();
        if (chunkSelect) chunkSelect.value = String(preferences.chunkSizeBytes);
        if (retrySelect) retrySelect.value = String(preferences.retryAttempts);
        if (autoInput) autoInput.checked = preferences.autoSync;
    } catch (loadError) { setRowNotice(row, `Cannot load: ${loadError}`, true); }
    row.querySelector<HTMLButtonElement>('#save-sync-defaults')?.addEventListener('click', async (event) => {
        const button = event.currentTarget as HTMLButtonElement;
        if (!chunkSelect || !retrySelect || !autoInput || !hasGoBindings()) return;
        await withWorkingButton(button, 'Saving...', async () => {
            await SaveSyncPreferences(Number(chunkSelect.value), Number(retrySelect.value), autoInput.checked);
            window.dispatchEvent(new Event('filesync-settings-changed'));
            setRowNotice(row, 'Saved', false);
        }, error => setRowNotice(row, `Couldn't save: ${error}`, true));
    });
}

// renderStoragePage shows local folder sizes and safe stale-transfer cleanup.
async function renderStoragePage(content: HTMLElement) {
    const row = createSettingsRow(FolderSync, 'Local storage health', 'Review FileSync storage without sending or deleting synced files.');
    row.classList.add('settings-row-stack');
    row.querySelector('.settings-row-text')?.insertAdjacentHTML('beforeend', '<div id="storage-health" class="settings-storage-grid">Loading storage health…</div><div class="settings-row-actions"><button id="clean-stale-staging" class="settings-action" type="button">Clean old interrupted transfers</button><span class="settings-saved" role="status"></span></div><p class="settings-note">Only staging folders inactive for more than 24 hours are removed. Chunk cache and recent resumable work stay intact.</p>');
    content.appendChild(row);
    const renderHealth = async () => {
        const healthTarget = row.querySelector<HTMLElement>('#storage-health');
        if (!healthTarget || !hasGoBindings()) return;
        try {
            const health = await GetStorageHealth();
            healthTarget.replaceChildren(storageItem('Synced Files', formatBytes(health.syncedFilesBytes), 'synced'), storageItem('Chunk cache', formatBytes(health.chunkCacheBytes), 'chunks'), storageItem('Reconstructed files', 'Open folder', 'reconstructed'), storageItem('Performance logs', formatBytes(health.performanceLogBytes), 'logs'));
            const stale = document.createElement('p'); stale.className = 'settings-note';
            stale.textContent = health.staleTransferFolders === 0 ? 'No old interrupted transfers found.' : `${health.staleTransferFolders} old interrupted transfer folder(s) can be cleaned.`;
            healthTarget.appendChild(stale);
        } catch (loadError) { healthTarget.textContent = `Cannot load storage health: ${loadError}`; }
    };
    await renderHealth();
    row.querySelector<HTMLButtonElement>('#clean-stale-staging')?.addEventListener('click', async (event) => {
        if (!hasGoBindings()) return;
        await withWorkingButton(event.currentTarget as HTMLButtonElement, 'Cleaning...', async () => {
            await CleanStaleTransferStaging(); await renderHealth(); setRowNotice(row, 'Cleanup complete', false);
        }, error => setRowNotice(row, `Couldn't clean: ${error}`, true));
    });
}

// renderDesktopPage controls local notification and close-to-tray behavior.
async function renderDesktopPage(content: HTMLElement) {
    const row = createSettingsRow(Settings, 'Desktop behavior', 'Keep FileSync available for incoming LAN transfers while it is out of sight.');
    row.classList.add('settings-row-stack');
    row.querySelector('.settings-row-text')?.insertAdjacentHTML('beforeend', '<div class="settings-inline-controls"><label class="settings-toggle"><input id="desktop-notifications" type="checkbox"> <span>Show desktop notifications for conflicts and automatic sync results</span></label><label class="settings-toggle"><input id="desktop-close-to-tray" type="checkbox"> <span>Close window to the FileSync tray icon instead of exiting</span></label></div><div class="settings-row-actions"><button id="save-desktop-preferences" class="settings-action" type="button">Save desktop behavior</button><span class="settings-saved" role="status"></span></div>');
    content.appendChild(row);
    const notificationInput = row.querySelector<HTMLInputElement>('#desktop-notifications');
    const trayInput = row.querySelector<HTMLInputElement>('#desktop-close-to-tray');
    if (!hasGoBindings()) return;
    try {
        const preferences = await GetDesktopPreferences();
        if (notificationInput) notificationInput.checked = preferences.notificationsEnabled;
        if (trayInput) trayInput.checked = preferences.closeToTray;
    } catch (loadError) { setRowNotice(row, `Cannot load: ${loadError}`, true); }
    row.querySelector<HTMLButtonElement>('#save-desktop-preferences')?.addEventListener('click', async (event) => {
        if (!notificationInput || !trayInput || !hasGoBindings()) return;
        await withWorkingButton(event.currentTarget as HTMLButtonElement, 'Saving...', async () => {
            await SaveDesktopPreferences(notificationInput.checked, trayInput.checked);
            window.dispatchEvent(new Event('filesync-desktop-preferences-changed'));
            setRowNotice(row, 'Saved', false);
        }, error => setRowNotice(row, `Couldn't save: ${error}`, true));
    });
}

// renderSecurityPage provides device naming and deliberate client pairing cleanup.
async function renderSecurityPage(content: HTMLElement) {
    const row = createSettingsRow(ShieldCheck, 'Device identity and pairing', 'Change this device name or remove saved client pairing credentials.');
    row.classList.add('settings-row-stack');
    row.querySelector('.settings-row-text')?.insertAdjacentHTML('beforeend', '<div class="settings-inline-controls"><label>Device name <input id="device-name-input" class="settings-input" maxlength="64" autocomplete="off"></label></div><div class="settings-row-actions"><button id="save-device-name" class="settings-action" type="button">Save device name</button><button id="clear-pairing" class="settings-action settings-danger" type="button">Clear saved pairing</button><span class="settings-saved" role="status"></span></div><p class="settings-note">Clearing pairing disconnects this client from its coordinator. It does not delete synced files, chunks, or performance evidence.</p>');
    content.appendChild(row);
    const nameInput = row.querySelector<HTMLInputElement>('#device-name-input');
    if (!hasGoBindings()) return;
    try {
        const status = await GetRegistrationStatus();
        if (nameInput) nameInput.value = status.deviceName;
        // A coordinator has no upstream pairing credentials to clear.
        const clearButton = row.querySelector<HTMLButtonElement>('#clear-pairing');
        if (clearButton && status.coordinator) {
            clearButton.disabled = true;
            clearButton.title = 'A coordinator does not have client pairing credentials to clear.';
        }
    }
    catch (loadError) { setRowNotice(row, `Cannot load: ${loadError}`, true); }
    row.querySelector<HTMLButtonElement>('#save-device-name')?.addEventListener('click', async (event) => {
        if (!nameInput || !hasGoBindings()) return;
        await withWorkingButton(event.currentTarget as HTMLButtonElement, 'Saving...', async () => {
            await SetDeviceName(nameInput.value.trim()); window.dispatchEvent(new Event('filesync-registration-changed'));
            setRowNotice(row, 'Device name saved', false);
        }, error => setRowNotice(row, `Couldn't save: ${error}`, true));
    });
    row.querySelector<HTMLButtonElement>('#clear-pairing')?.addEventListener('click', async (event) => {
        if (!hasGoBindings() || !window.confirm('Clear saved pairing credentials? You will need a new pairing code to reconnect.')) return;
        await withWorkingButton(event.currentTarget as HTMLButtonElement, 'Clearing...', async () => {
            await ClearCoordinatorCredentials(); window.dispatchEvent(new Event('filesync-registration-changed'));
            setRowNotice(row, 'Saved pairing cleared', false);
        }, error => setRowNotice(row, `Couldn't clear: ${error}`, true));
    });
}

// renderReportsPage exports existing measurement CSVs without uploading any data.
async function renderReportsPage(content: HTMLElement) {
    const row = createSettingsRow(Download, 'Export performance evidence', 'Create a ZIP containing local sync and conflict CSV metrics plus a short README.');
    row.classList.add('settings-row-stack');
    row.querySelector('.settings-row-text')?.insertAdjacentHTML('beforeend', '<div class="settings-row-actions"><button id="export-performance-report" class="settings-action" type="button">Export performance report</button><span class="settings-saved" role="status"></span></div><p class="settings-note">The save dialog lets you choose the destination. No FileSync data is uploaded.</p>');
    content.appendChild(row);
    row.querySelector<HTMLButtonElement>('#export-performance-report')?.addEventListener('click', async (event) => {
        if (!hasGoBindings()) return;
        await withWorkingButton(event.currentTarget as HTMLButtonElement, 'Exporting...', async () => {
            const reportPath = await ExportPerformanceReport(); setRowNotice(row, reportPath ? 'Report exported' : 'Export cancelled', false);
        }, error => setRowNotice(row, `Couldn't export: ${error}`, true));
    });
}

// renderArchivePage preserves the existing archive retention control.
async function renderArchivePage(content: HTMLElement) {
    const autoDeleteRow = createSettingsRow(Clock, 'Delete archived files automatically', 'Removes files from the archive after the chosen time.');
    autoDeleteRow.insertAdjacentHTML('beforeend', `<span class="settings-saved" role="status"></span><select id="archive-auto-delete">${autoDeleteChoices.map(choice => `<option value="${choice.value}">${choice.label}</option>`).join('')}</select>`);
    const lockRow = createSettingsRow(Lock, 'Archived files stay locked for at least 15 days', 'A shorter period only applies to newly archived files.');
    lockRow.classList.add('settings-row-info'); content.append(autoDeleteRow, lockRow);
    const dropdown = autoDeleteRow.querySelector<HTMLSelectElement>('#archive-auto-delete');
    if (!hasGoBindings()) return;
    try { const settings = await GetArchiveSettings(); if (dropdown) dropdown.value = settings.autoDeleteDays; }
    catch (loadError) { setRowNotice(autoDeleteRow, `Cannot load: ${loadError}`, true); }
    dropdown?.addEventListener('change', () => { void saveAutoDelete(dropdown.value, autoDeleteRow); });
}

// saveAutoDelete persists the archive retention selection.
async function saveAutoDelete(autoDeleteDays: string, row: HTMLElement) {
    if (!hasGoBindings()) return;
    try { await SaveArchiveSettings(autoDeleteDays); setRowNotice(row, 'Saved', false); }
    catch (saveError) { setRowNotice(row, `Couldn't save: ${saveError}`, true); }
}

// createSettingsRow builds the shared card structure used by each group.
function createSettingsRow(icon: Parameters<typeof createLucideIcon>[0], title: string, description: string): HTMLDivElement {
    const row = document.createElement('div'); row.className = 'settings-row';
    row.innerHTML = '<span class="settings-icon"></span><div class="settings-row-text"><p class="settings-row-title"></p><p></p></div>';
    row.querySelector('.settings-icon')?.appendChild(createLucideIcon(icon, { size: 16 }));
    const text = row.querySelector('.settings-row-text');
    const titleElement = text?.querySelector('.settings-row-title');
    const descriptionElement = text?.querySelector('p:not(.settings-row-title)');
    if (titleElement) titleElement.textContent = title;
    if (descriptionElement) descriptionElement.textContent = description;
    return row;
}

// storageItem builds an openable storage summary item.
function storageItem(label: string, value: string, location: string): HTMLElement {
    const item = document.createElement('button'); item.className = 'settings-storage-item'; item.type = 'button';
    item.innerHTML = `<span>${label}</span><strong>${value}</strong>`; item.title = `Open ${label}`;
    item.addEventListener('click', () => { if (hasGoBindings()) void OpenStorageLocation(location); });
    return item;
}

// withWorkingButton gives every asynchronous settings action immediate feedback.
async function withWorkingButton(button: HTMLButtonElement, workingLabel: string, action: () => Promise<void>, onError: (error: unknown) => void) {
    const originalLabel = button.textContent ?? ''; button.disabled = true; button.textContent = workingLabel;
    try { await action(); } catch (error) { onError(error); } finally { button.disabled = false; button.textContent = originalLabel; }
}

// setRowNotice keeps a result message inside its current card.
function setRowNotice(row: HTMLElement, message: string, isError: boolean) {
    const note = row.querySelector<HTMLElement>('.settings-saved'); if (!note) return;
    note.textContent = message; note.classList.toggle('settings-saved-error', isError);
    window.clearTimeout(savedTimer);
    if (!isError) savedTimer = window.setTimeout(() => { note.textContent = ''; }, 3000);
}

// formatBytes keeps local storage quantities readable in the desktop utility.
function formatBytes(bytes: number): string {
    if (bytes < 1024) return `${bytes} B`;
    if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KiB`;
    return `${(bytes / (1024 * 1024)).toFixed(1)} MiB`;
}
