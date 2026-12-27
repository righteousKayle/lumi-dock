import AppKit
import ScreenCaptureKit
import AVFoundation

// SCRecordingOutput owns H.264 encoding and closes the movie asynchronously.
final class Recorder: NSObject, SCRecordingOutputDelegate, SCStreamDelegate {
    func recordingOutputDidStartRecording(_ recordingOutput: SCRecordingOutput) {
        FileHandle.standardOutput.write(Data("frame=1\n".utf8))
    }
    func recordingOutputDidFinishRecording(_ recordingOutput: SCRecordingOutput) {
        exit(EXIT_SUCCESS)
    }
    func recordingOutput(_ recordingOutput: SCRecordingOutput, didFailWithError error: Error) {
        fail(error)
    }
    func stream(_ stream: SCStream, didStopWithError error: Error) {
        fail(error)
    }
    func fail(_ error: Error) -> Never {
        FileHandle.standardError.write(Data(error.localizedDescription.utf8))
        exit(EXIT_FAILURE)
    }
}

@main
struct Capture {
    static func main() async throws {
        let args = CommandLine.arguments
        guard args.count == 3, ["record","preview"].contains(args[1]) else { exit(2) }
        let content = try await SCShareableContent.excludingDesktopWindows(false, onScreenWindowsOnly: true)
        guard let display = content.displays.first(where: { $0.displayID == CGMainDisplayID() }) else { exit(1) }
        let filter = SCContentFilter(display: display, excludingWindows: [])
        let cfg = SCStreamConfiguration()
        let preview = args[1] == "preview"
        cfg.width = min(display.width, preview ? (Int(args[2]) ?? 640) : 1920) / 2 * 2
        cfg.height = max(2, display.height * cfg.width / display.width / 2 * 2)
        cfg.minimumFrameInterval = CMTime(value: 1, timescale: 24)
        cfg.capturesAudio = false
        cfg.captureMicrophone = false
        cfg.showsCursor = true
        if preview {
            let image = try await SCScreenshotManager.captureImage(contentFilter: filter, configuration: cfg)
            guard let bytes = NSBitmapImageRep(cgImage: image).representation(using: .jpeg,
                properties: [.compressionFactor: 0.75]) else { exit(1) }
            FileHandle.standardOutput.write(bytes)
            return
        }

        let delegate = Recorder()
        let stream = SCStream(filter: filter, configuration: cfg, delegate: delegate)
        let media = SCRecordingOutputConfiguration()
        media.outputURL = URL(fileURLWithPath: args[2])
        media.outputFileType = .mp4
        media.videoCodecType = .h264
        let output = SCRecordingOutput(configuration: media, delegate: delegate)
        try stream.addRecordingOutput(output)
        try await stream.startCapture()
        _ = await Task.detached { readLine() }.value
        try await stream.stopCapture()
        // Wait for didFinishRecording before allowing the Agent to hash the file.
        try await Task.sleep(nanoseconds: 4_000_000_000)
        withExtendedLifetime((stream, output, delegate)) { exit(1) }
    }
}
