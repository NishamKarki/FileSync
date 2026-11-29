// Author: Santosh Tripathee
// Settings page in the Windows Settings layout: back arrow and "Settings" header,
// group navigation on the left, and the selected group's rows on the right.

import { GetArchiveSettings, SaveArchiveSettings } from '../wailsjs/go/main/App';
import { Archive, ArrowLeft, Clock, Lock, createLucideIcon } from './icons';

import './settings-page.css';

function hasGoBindings(): boolean {
    return Boolean((window as { go?: unknown }).go);
}

// Archive auto-delete choices. The values match archiveAutoDeleteChoices in archive.go.
const autoDeleteChoices = [
    { value: 'off', label: 'Off' },
    { value: '15', label: '15 days' },
    { value: '30', label: '30 days' },
    { value: '45', label: '45 days' },
];

// The groups in the left list, in order. Each one draws its own page.
const settingsGroups = [
    { id: 'archive', title: 'Archive', icon: Archive, render: renderArchivePage },
];

let settingsButton: HTMLButtonElement | null = null;
let settingsPage: HTMLDivElement | null = null;
let selectedGroupID = settingsGroups[0].id;
let savedTimer: number | undefined;

// Called once by main-window.ts, after the main window is on the screen
export function setupSettingsPage() {
    settingsButton = document.querySelector<HTMLButtonElement>('#settings-button');
    settingsButton?.addEventListener('click', openSettingsPage);

    settingsPage = document.createElement('div');
    settingsPage.id = 'settings-page';
    settingsPage.className = 'settings-page';
    settingsPage.hidden = true;
    settingsPage.innerHTML = `
        <header class="settings-top">
            <button id="settings-back" class="settings-back" type="button" aria-label="Back to workspace"></button>
            <span>Settings</span>
        </header>
        <div class="settings-body">
            <nav id="settings-nav" class="settings-nav" aria-label="Settings groups"></nav>
            <main id="settings-content" class="settings-content"></main>
        </div>`;
    settingsPage.querySelector('#settings-back')?.appendChild(createLucideIcon(ArrowLeft, { size: 16 }));
    document.body.appendChild(settingsPage);

    document.getElementById('settings-back')?.addEventListener('click', closeSettingsPage);

    // Esc works like the back arrow
    document.addEventListener('keydown', (keyEvent) => {
        if (keyEvent.key === 'Escape' && settingsPage && !settingsPage.hidden) closeSettingsPage();
    });
}

function openSettingsPage() {
    if (!settingsPage) return;
    settingsPage.hidden = false;
    renderNav();
    void showGroup(selectedGroupID);
    document.getElementById('settings-back')?.focus();
}

function closeSettingsPage() {
    if (settingsPage) settingsPage.hidden = true;
    settingsButton?.focus();
}

// Left list of groups, with the open one highlighted
function renderNav() {
    const nav = document.getElementById('settings-nav');
    if (!nav) return;
    nav.replaceChildren();
    for (const group of settingsGroups) {
        const item = document.createElement('button');
        item.type = 'button';
        item.className = 'settings-nav-item';
        item.classList.toggle('selected', group.id === selectedGroupID);

        const iconWrap = document.createElement('span');
        iconWrap.className = 'settings-icon';
        iconWrap.appendChild(createLucideIcon(group.icon, { size: 16 }));

        const label = document.createElement('span');
        label.textContent = group.title;
        item.append(iconWrap, label);
        item.addEventListener('click', () => {
            selectedGroupID = group.id;
            renderNav();
            void showGroup(group.id);
        });
        nav.appendChild(item);
    }
}

async function showGroup(groupID: string) {
    const content = document.getElementById('settings-content');
    const group = settingsGroups.find(settingsGroup => settingsGroup.id === groupID);
    if (!content || !group) return;
    content.replaceChildren();
    const heading = document.createElement('h1');
    heading.textContent = group.title;
    content.appendChild(heading);
    await group.render(content);
}

// Archive page: one setting row, saved as soon as it changes
async function renderArchivePage(content: HTMLElement) {
    const autoDeleteRow = document.createElement('div');
    autoDeleteRow.className = 'settings-row';
    autoDeleteRow.innerHTML = `
        <span class="settings-icon" data-slot="clock"></span>
        <div class="settings-row-text">
            <label for="archive-auto-delete">Delete archived files automatically</label>
            <p>Removes files from the archive after the chosen time</p>
        </div>
        <span id="archive-saved" class="settings-saved" role="status"></span>
        <select id="archive-auto-delete">
            ${autoDeleteChoices.map(choice => `<option value="${choice.value}">${choice.label}</option>`).join('')}
        </select>`;
    autoDeleteRow.querySelector('[data-slot="clock"]')?.appendChild(createLucideIcon(Clock, { size: 16 }));

    const lockRow = document.createElement('div');
    lockRow.className = 'settings-row settings-row-info';
    lockRow.innerHTML = `
        <span class="settings-icon" data-slot="lock"></span>
        <div class="settings-row-text">
            <p class="settings-row-title">Archived files stay locked for at least 15 days</p>
            <p>A shorter period only applies to newly archived files</p>
        </div>`;
    lockRow.querySelector('[data-slot="lock"]')?.appendChild(createLucideIcon(Lock, { size: 16 }));

    content.append(autoDeleteRow, lockRow);

    const dropdown = autoDeleteRow.querySelector<HTMLSelectElement>('#archive-auto-delete');
    if (!hasGoBindings()) {
        if (dropdown) dropdown.value = 'off';
        return;
    }

    try {
        const settings = await GetArchiveSettings();
        if (dropdown) dropdown.value = settings.autoDeleteDays;
    } catch (loadError) {
        showSaved(`Cannot load: ${loadError}`, true);
    }
    dropdown?.addEventListener('change', () => { void saveAutoDelete(dropdown.value); });
}

async function saveAutoDelete(autoDeleteDays: string) {
    if (!hasGoBindings()) return;
    try {
        await SaveArchiveSettings(autoDeleteDays);
        showSaved('Saved', false);
    } catch (saveError) {
        showSaved(`Couldn't save: ${saveError}`, true);
    }
}

// Small "Saved" note next to the dropdown that disappears after 2 seconds
function showSaved(message: string, isError: boolean) {
    const note = document.getElementById('archive-saved');
    if (!note) return;
    note.textContent = message;
    note.classList.toggle('settings-saved-error', isError);
    window.clearTimeout(savedTimer);
    if (!isError) savedTimer = window.setTimeout(() => { note.textContent = ''; }, 2000);
}
