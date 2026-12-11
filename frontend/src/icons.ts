/*
 * This shared icon utility was written by Rabindra Neupane.
 * It keeps FileSync's Lucide icons consistent across navigation items,
 * buttons, dialogs, and other interface controls.
 */

import {
    Activity,
    AlertTriangle,
    Archive,
    ArrowLeft,
    ArrowLeftRight,
    Check,
    CheckCircle2,
    ChevronDown,
    ChevronRight,
    Clock,
    Copy,
    Download,
    File,
    Folder,
    FolderPlus,
    FolderSync,
    Laptop,
    Lock,
    MoreHorizontal,
    Network,
    Plus,
    RefreshCw,
    ScrollText,
    Search,
    Send,
    Settings,
    ShieldCheck,
    SlidersHorizontal,
    Terminal,
    Trash2,
    X,
    createElement,
    type IconNode,
} from 'lucide';


/*
 * Expose the application's Lucide icons from one module so frontend
 * modules can import them from one shared location.
 */
export {
    Activity,
    AlertTriangle,
    Archive,
    ArrowLeft,
    ArrowLeftRight,
    Check,
    CheckCircle2,
    ChevronDown,
    ChevronRight,
    Clock,
    Copy,
    Download,
    File,
    Folder,
    FolderPlus,
    FolderSync,
    Laptop,
    Lock,
    MoreHorizontal,
    Network,
    Plus,
    RefreshCw,
    ScrollText,
    Search,
    Send,
    Settings,
    ShieldCheck,
    SlidersHorizontal,
    Terminal,
    Trash2,
    X
};


/*
 * This icon helper was implemented by Rabindra Neupane.
 *
 * Assemble an inline SVG element from a Lucide icon definition while applying
 * FileSync's shared default size, stroke width, CSS class, and accessibility
 * settings.
 */
export function createLucideIcon(
    iconNode: IconNode,
    options: { size?: number; strokeWidth?: number; className?: string } = {},
): SVGElement {

    // Use FileSync's standard 16px icon size unless the caller overrides it.
    const iconSize = options.size ?? 16;

    // Apply the normal Lucide stroke weight unless a different weight is requested.
    const strokeWidth = options.strokeWidth ?? 1.75;

    // Append custom classes while preserving the base lucide-icon class.
    const className = options.className
        ? `lucide-icon ${options.className}`
        : 'lucide-icon';

    /*
     * The SVG is decorative because the surrounding button or control already
     * provides its accessible label.
     */
    return createElement(iconNode, {
        width: iconSize,
        height: iconSize,
        'stroke-width': strokeWidth,
        class: className,
        'aria-hidden': 'true',
    });
}


/*
 * This icon mounting helper was implemented by Rabindra Neupane.
 *
 * Update the contents of a target element with a generated Lucide icon.
 * The target may be provided directly or located through a CSS selector.
 */
export function mountIcon(
    selectorOrElement: string | Element | null,
    iconNode: IconNode,
    options: { size?: number; strokeWidth?: number; className?: string } = {},
): void {

    // Find the target element by selector or use the supplied element directly.
    const targetElement = typeof selectorOrElement === 'string'
        ? document.querySelector(selectorOrElement)
        : selectorOrElement;

    // Some controls are optional, so silently skip mounting when none exists.
    if (!targetElement) return;

    // Replace any previous contents so each icon slot contains only one icon.
    targetElement.replaceChildren(
        createLucideIcon(iconNode, options),
    );
}