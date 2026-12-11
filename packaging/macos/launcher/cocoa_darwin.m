// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

// Cocoa and Metal calls for cocoa_darwin.go.
#import <Cocoa/Cocoa.h>
#import <Metal/Metal.h>
#include <stdlib.h>
#include <string.h>

extern void plypadReopened(void);

static void bringToFront(void) {
	[NSApplication sharedApplication];
	[NSApp activateIgnoringOtherApps:YES];
}

char *plypadChooseFolder(const char *message, const char *start) {
	char *out = NULL;
	@autoreleasepool {
		bringToFront();
		NSOpenPanel *p = [NSOpenPanel openPanel];
		p.canChooseFiles = NO;
		p.canChooseDirectories = YES;
		p.canCreateDirectories = YES;
		p.allowsMultipleSelection = NO;
		p.message = [NSString stringWithUTF8String:message];
		p.prompt = @"Choose";
		if (start[0] != 0) {
			p.directoryURL = [NSURL fileURLWithPath:[NSString stringWithUTF8String:start] isDirectory:YES];
		}
		if ([p runModal] == NSModalResponseOK && p.URL != nil) {
			out = strdup(p.URL.path.fileSystemRepresentation);
		}
	}
	return out;
}

void plypadAlert(const char *title, const char *text) {
	@autoreleasepool {
		bringToFront();
		NSAlert *a = [[NSAlert alloc] init];
		a.alertStyle = NSAlertStyleWarning;
		a.messageText = [NSString stringWithUTF8String:title];
		a.informativeText = [NSString stringWithUTF8String:text];
		[a addButtonWithTitle:@"OK"];
		[a runModal];
		[a release];
	}
}

unsigned long long plypadGPUWorkingSet(void) {
	unsigned long long v = 0;
	@autoreleasepool {
		id<MTLDevice> d = MTLCreateSystemDefaultDevice();
		if (d != nil) {
			if (d.hasUnifiedMemory) {
				v = d.recommendedMaxWorkingSetSize;
			}
			[d release];
		}
	}
	return v;
}

@interface PlypadReopen : NSObject
- (void)handle:(NSAppleEventDescriptor *)event reply:(NSAppleEventDescriptor *)reply;
@end

@implementation PlypadReopen
- (void)handle:(NSAppleEventDescriptor *)event reply:(NSAppleEventDescriptor *)reply {
	plypadReopened();
}
@end

// plypadWatchReopen replaces AppKit's handler for the reopen event ('aevt'/'rapp'),
// which an app without windows would otherwise ignore. Call it after launch.
void plypadWatchReopen(void) {
	static PlypadReopen *h = nil;
	if (h != nil) {
		return;
	}
	h = [[PlypadReopen alloc] init];
	[[NSAppleEventManager sharedAppleEventManager] setEventHandler:h
	                                                   andSelector:@selector(handle:reply:)
	                                                 forEventClass:'aevt'
	                                                    andEventID:'rapp'];
}
