// SPDX-License-Identifier: GPL-2.0-or-later

import AVFoundation

/// Turns S16LE samples into AAC-LC access units. Not thread-safe.
final class AudioCompressor {
    private let input: AVAudioFormat
    private let output: AVAudioFormat
    private let converter: AVAudioConverter
    private let rate: UInt32
    private let channels: UInt8

    /// nil for a format that AAC does not take.
    init?(like frame: AudioFrame) {
        guard let input = AVAudioFormat(
            commonFormat: .pcmFormatInt16, sampleRate: Double(frame.sampleRate),
            channels: AVAudioChannelCount(frame.channels), interleaved: true
        ), let output = AVAudioFormat(settings: [
            AVFormatIDKey: kAudioFormatMPEG4AAC,
            AVSampleRateKey: Double(frame.sampleRate),
            AVNumberOfChannelsKey: Int(frame.channels),
        ]), (1...2).contains(frame.channels), let converter = AVAudioConverter(from: input, to: output) else { return nil }
        converter.bitRate = 128_000
        self.input = input
        self.output = output
        self.converter = converter
        rate = frame.sampleRate
        channels = frame.channels
    }

    func fits(_ frame: AudioFrame) -> Bool { frame.sampleRate == rate && frame.channels == channels }

    /// The units that are complete, which can be none.
    func compress(_ pcm: Data) -> [Data] {
        let frames = pcm.count / (2 * Int(channels))
        guard frames > 0, let samples = AVAudioPCMBuffer(pcmFormat: input, frameCapacity: AVAudioFrameCount(frames)) else { return [] }
        samples.frameLength = AVAudioFrameCount(frames)
        pcm.withUnsafeBytes { bytes in
            samples.mutableAudioBufferList.pointee.mBuffers.mData?.copyMemory(
                from: bytes.baseAddress!, byteCount: frames * 2 * Int(channels)
            )
        }
        var units: [Data] = []
        var given = false
        while true {
            let packets = AVAudioCompressedBuffer(
                format: output, packetCapacity: 8, maximumPacketSize: converter.maximumOutputPacketSize
            )
            var error: NSError?
            let status = converter.convert(to: packets, error: &error) { _, state in
                defer { given = true }
                state.pointee = given ? .noDataNow : .haveData
                return given ? nil : samples
            }
            if let descriptions = packets.packetDescriptions {
                for i in 0..<Int(packets.packetCount) {
                    let d = descriptions[i]
                    units.append(Data(bytes: packets.data + Int(d.mStartOffset), count: Int(d.mDataByteSize)))
                }
            }
            guard status == .haveData, packets.packetCount > 0 else { return units }
        }
    }
}
