#pragma once
#import <AppKit/AppKit.h>
#include <poll.h>
#include <unistd.h>
#include <string>

struct Metrics {
  int width = 0, height = 0, clicks = 0, index = 0, depth = 0, seq = 0;
  bool operator!=(const Metrics &other) const {
    return width != other.width || height != other.height || clicks != other.clicks ||
         index != other.index || depth != other.depth || seq != other.seq;
  }
};

// Both native hosts use the same line-oriented control pipe and bounded
// title fragments. Only allow the operations supported by the Go manager.
struct PreviewBridge {
  NSWindow *host;
  void (^execute)(NSString *);
  void (^sample)(int);
  NSView *content = nil;
  void (^screenshot)(int) = nil;
  bool hidden = false;
  std::string input, observation;
  int taskSeq = 0, part = 0;

  void dispatch(NSData *data) {
    NSDictionary *cmd = [NSJSONSerialization JSONObjectWithData:data options:0 error:nil];
    if (![cmd isKindOfClass:NSDictionary.class]) return;
    int seq = [cmd[@"seq"] intValue];
    NSString *op = cmd[@"op"];
    if ([op isEqual:@"abortAutomation"]) {
      if (taskSeq == seq && seq > 0) {
        taskSeq = 0;
        observation.clear();
        NSString *cancel = [NSString stringWithFormat:@"window.__workbenchCancel(%d)", seq];
        execute(cancel);
      }
      return;
    }
    if ([op isEqual:@"sampleLaunch"]) {
      if (sample) sample(seq);
      else printf("PREVIEW rejected %d\n", seq);
      return;
    }
    if ([op isEqual:@"screenshot"]) {
      if (screenshot && content && !hidden) screenshot(seq);
      else printf("PREVIEW rejected %d\n", seq);
      return;
    }
    if ([op isEqual:@"hide"] || [op isEqual:@"show"]) {
      bool hide = [op isEqual:@"hide"];
      if (host.miniaturized) [host deminiaturize:nil];
      if (hide) {
        [host orderOut:nil];
      } else {
        [NSApp activate];
        [host makeKeyAndOrderFront:nil];
        [host makeFirstResponder:content];
      }
      hidden = !host.visible;
      if (hide != hidden) printf("PREVIEW rejected %d\n", seq);
      else printf("PREVIEW visibility %d %d\n", seq, hidden ? 1 : 0);
      return;
    }
    if (!content || hidden ||
        ![@[@"navigateTo", @"redirectTo", @"reLaunch", @"switchTab", @"automation"] containsObject:op]) {
      printf("PREVIEW rejected %d\n", seq);
      return;
    }
    taskSeq = [op isEqual:@"automation"] ? seq : 0;
    part = 0;
    observation.clear();
    NSString *payload = [data base64EncodedStringWithOptions:0];
    NSString *call = [NSString stringWithFormat:@"window.__workbenchNavigate('%@')", payload];
    execute(call);
  }

  bool closed() {
    struct pollfd control = {STDIN_FILENO, POLLIN, 0};
    bool eof = false;
    if (poll(&control, 1, 0) > 0) {
      char buf[4096];
      ssize_t count = read(STDIN_FILENO, buf, sizeof(buf));
      if (count <= 0) eof = true;
      else {
        input.append(buf, count);
        size_t end;
        while ((end = input.find('\n')) != std::string::npos) {
          dispatch([NSData dataWithBytes:input.data() length:end]);
          input.erase(0, end + 1);
        }
        if (input.size() > 32768) eof = true;
      }
    }
    return eof || (!hidden && !host.visible && !host.miniaturized);
  }

  void receiveDirect(int seq, const std::string &payload) {
    if (!taskSeq || seq != taskSeq || payload.empty() || payload.size() > 45000) return;
    if (payload.find_first_not_of("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/=") != std::string::npos) {
      return;
    }
    printf("PREVIEW observation %d %s\n", seq, payload.c_str());
    taskSeq = 0;
    part = 0;
    observation.clear();
  }

  void receive(const std::string &fragment) {
    // The SDK bounds document titles. Pull one bounded Base64 fragment at
    // a time from the local page and restore its normal numeric status.
    if (taskSeq) {
      int seq = 0, index = 0, total = 0, offset = 0;
      if (sscanf(fragment.c_str(), "WorkbenchUI-%9d-%2d-%2d-%n", &seq, &index, &total, &offset) == 3 &&
          offset > 0 && seq == taskSeq && index == part && total > index && total <= 49) {
        const auto chunk = fragment.substr(offset);
        if (!chunk.empty() && chunk.size() <= 900 &&
            chunk.find_first_not_of("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/=") == std::string::npos) {
          observation += chunk;
          ++part;
          NSString *next = [NSString stringWithFormat:@"window.__workbenchNext(%d,%d)", seq, part];
          execute(next);
          if (part == total) {
            printf("PREVIEW observation %d %s\n", seq, observation.c_str());
            taskSeq = 0;
            observation.clear();
          }
        }
      }
    }
  }
};
