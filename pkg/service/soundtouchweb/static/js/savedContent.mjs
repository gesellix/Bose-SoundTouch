import { canonicalLocation } from './contentLocation.mjs';
import { identityOf } from './recentsArt.mjs';

const NON_REPLAYABLE_SOURCES = new Set(['STANDBY', 'INVALID_SOURCE', 'AUX', 'AIRPLAY', 'RAOP', 'BLUETOOTH']);

export function saveableContent(item) {
    const source = item?.Source?.trim().toUpperCase();
    return !!source && !!item?.Location?.trim() && !NON_REPLAYABLE_SOURCES.has(source);
}

export function nowPlayingSavedItem(nowPlaying) {
    const item = nowPlaying?.ContentItem;
    if (!saveableContent(item) || NON_REPLAYABLE_SOURCES.has(nowPlaying.Source?.trim().toUpperCase())) return null;
    return {
        ...item,
        ItemName: item.ItemName || nowPlaying.StationName || nowPlaying.Track,
        ContainerArt: item.ContainerArt || nowPlaying.Art?.URL,
    };
}

export function savedIdentity(item) {
    const source = item?.Source?.trim();
    if (source && source !== item.Source) {
        // The server trims the source only when choosing the location comparison rule.
        return identityOf({ ...item, Location: canonicalLocation(source, item.Location) });
    }
    return identityOf(item);
}

export function savedRequestItem(item) {
    return {
        source: item.Source,
        source_account: item.SourceAccount,
        location: item.Location,
        type: item.Type,
        name: item.ItemName,
        container_art: item.ContainerArt,
    };
}

export function savedEntry(entry) {
    const item = entry?.content_item;
    if (typeof entry?.id !== 'string' || !entry.id ||
        typeof item?.source !== 'string' || !item.source.trim() ||
        typeof item?.location !== 'string' || !item.location.trim()) {
        throw new Error('Invalid saved item.');
    }
    return {
        id: entry.id,
        item: {
            Source: item.source,
            SourceAccount: item.source_account,
            Location: item.location,
            Type: item.type,
            ItemName: item.name,
            ContainerArt: item.container_art,
        },
    };
}
