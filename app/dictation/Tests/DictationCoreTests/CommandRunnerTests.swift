import XCTest
@testable import DictationCore

/// The executor behind the session's `CommandRunner` seam, and the resolver over a real observation.
final class CommandRunnerTests: XCTestCase {
    /// One recorder for every executor seam.
    private final class Rig: AXActions, AppLauncher, KeyPoster, Settler, CommandClock, CommandEnvironment, SymbolicHotKeySource {
        var calls: [String] = []
        var questions: [String] = []
        var resolver: ElementResolver = Fixed()
        var frontmostBundleID: String?
        var focusedIsMessageComposer = false
        var isSecureInputOn = false
        var focus = FocusSnapshot(elementRole: "AXTextField")
        var language = CommandLanguage.en

        struct Fixed: ElementResolver {
            func element(forID id: String) -> ElementLookup { id == "e1" ? .found(.init(id: "e1", label: "Open")) : .missing }
            func element(forLabel label: String) -> ElementLookup { .missing }
        }

        func press(_ e: ResolvedElement) -> Bool { calls.append("press \(e.id)"); return true }
        func focus(_ e: ResolvedElement) -> Bool { true }
        func setValue(_ e: ResolvedElement, to text: String) -> Bool { true }
        func scroll(_ e: ResolvedElement, dy: Int) -> Bool { true }
        var slowOpen = false
        func open(_ nameOrBundleID: String) async -> FocusApp? {
            calls.append("open \(nameOrBundleID)")
            if slowOpen { try? await Task.sleep(nanoseconds: 300_000_000) }
            return FocusApp(pid: 900, bundleID: nil, name: nameOrBundleID)
        }
        func revalidate(_ e: ResolvedElement) -> String? { nil }
        func openTarget(_ target: String, app: String?) async -> FocusApp? { FocusApp(pid: 901, bundleID: nil, name: "h") }
        func pressMenu(path: [String]) -> MenuOutcome { .pressed }
        func menuStartsAtAppleMenu(_ path: [String]) -> Bool { false }
        func post(_ combo: KeyCombo) { calls.append("post") }
        func type(_ text: String) { calls.append("type") }
        func paste(_ text: String) { calls.append("paste") }
        func settle() async {}
        func sleep(milliseconds: Int) async {}
        func symbolicHotKeys() -> [String: Any]? { nil }

        func runner(stopped: @escaping () -> Bool = { false }) -> ExecutorRunner {
            ExecutorRunner(executor: CommandExecutor(
                resolver: resolver, ax: self, launcher: self, keys: self, hotkeys: HotkeyTable(source: self),
                environment: self, settler: self, clock: self, stopped: stopped,
                confirmGate: { [unowned self] question in questions.append(question); return true }))
        }
    }

    private func stream(_ lines: [String]) -> AsyncStream<String> {
        AsyncStream { c in lines.forEach { c.yield($0) }; c.finish() }
    }

    /// Mutation: dropping `isNoise` -> the fence and the blank line are parse errors that hold the run -> RED.
    func testFenceAndBlankLinesDoNotHoldACleanRun() async {
        let rig = Rig()
        let outcome = await rig.runner().run(lines: stream(["```", "say : looking", "", "press e1", "done : finished", "```swift", ""]))
        XCTAssertEqual(outcome, .finished([.say("looking"), .done("finished")]))
        XCTAssertEqual(rig.calls, ["press e1"])
    }

    func testAFailedLineReportsTheLinesAfterItAsNotRun() async {
        let rig = Rig()
        let outcome = await rig.runner().run(lines: stream(["press e1", "press e99", "say : x", "press e1"]))
        XCTAssertEqual(outcome, .failed(line: "press e99", error: "press e99: no such element", notRun: ["say : x", "press e1"]))
        XCTAssertEqual(rig.calls, ["press e1"], "nothing runs after the failure")
    }

    func testALineThatIsNotACommandIsInvalidNotFailed() async {
        let rig = Rig()
        let outcome = await rig.runner().run(lines: stream(["Sure, doing it", "press e1"]))
        XCTAssertEqual(outcome, .invalid(line: "Sure, doing it", error: "not a command", notRun: ["press e1"]))
        XCTAssertTrue(rig.calls.isEmpty)
    }

    func testAskEndsTheRunAndTheRestIsNotRun() async {
        let rig = Rig()
        let outcome = await rig.runner().run(lines: stream(["ask : which one?", "press e1"]))
        XCTAssertEqual(outcome, .finished([.ask("which one?")]))
        XCTAssertTrue(rig.calls.isEmpty)
    }

    /// The production path is the runner, not `run(lines:)`. Mutation: deleting the `stopped()` check at the top of
    /// `CommandExecutor.execute` -> the key and the press go out -> RED.
    func testNothingIsPostedThroughTheRunnerOnceStopped() async {
        let rig = Rig()
        let outcome = await rig.runner(stopped: { true }).run(lines: stream(["key cmd+n", "press e1", "text : hi"]))
        XCTAssertTrue(rig.calls.isEmpty, "\(rig.calls)")
        guard case .failed(_, let error, _) = outcome else { return XCTFail("a stopped run reports its first line as held: \(outcome)") }
        XCTAssertEqual(error, "stopped by the user")
    }

    /// Mutation: removing `if Task.isCancelled { break }` -> the buffered lines keep running -> RED.
    func testACancelledRunDoesNotStartTheLinesStillBuffered() async {
        let rig = Rig()
        rig.slowOpen = true
        let runner = rig.runner()
        let source = stream(["open A", "open B", "open C"])
        let task = Task { await runner.run(lines: source) }
        try? await Task.sleep(nanoseconds: 60_000_000)
        task.cancel()
        _ = await task.value
        XCTAssertEqual(rig.calls, ["open A"])
    }

    // MARK: the resolver over a real observation

    private struct Tree: AXNodeSource {
        var nodes: [Int: AXNodeRead<Int>]
        func read(_ element: Int) -> AXNodeRead<Int>? { nodes[element] }
    }

    private func observation() -> CommandObservation<Int> {
        let frame = CGRect(x: 10, y: 10, width: 50, height: 20)
        let tree = Tree(nodes: [
            1: AXNodeRead(role: "AXWindow", title: "W", description: nil, value: nil,
                          frame: CGRect(x: 0, y: 0, width: 300, height: 400), children: [2, 3]),
            2: AXNodeRead(role: "AXButton", title: "Send", description: nil, value: nil, frame: frame, children: []),
            3: AXNodeRead(role: "AXButton", title: nil, description: "Cancel", value: nil, frame: frame, children: []),
        ])
        return CommandObservation.build(source: tree, appName: "Mail", windows: [1], focusedWindow: 1, focusedElement: nil,
                                        selectedText: nil, now: { 0 })
    }

    func testTheResolverFillsTheLabelByIDAndByLabel() {
        let o = observation()
        let resolver = ObservationResolver(current: { o })
        XCTAssertEqual(resolver.element(forID: "e1"), .found(ResolvedElement(id: "e1", label: "Send", role: "AXButton")))
        XCTAssertEqual(resolver.element(forLabel: "Cancel"), .found(ResolvedElement(id: "e2", label: "Cancel", role: "AXButton")))
        XCTAssertEqual(resolver.element(forID: "e9"), .missing)
        XCTAssertEqual(resolver.element(forLabel: "Nope"), .missing)
    }

    func testAnUnreadObservationResolvesNothing() {
        let resolver = ObservationResolver<Int>(current: { nil })
        XCTAssertEqual(resolver.element(forID: "e1"), .missing)
    }

    /// A risky label reaches the gate through the real resolver. Mutation: passing `label: nil` -> no question -> RED.
    func testARiskyLabelFromTheObservationReachesTheConfirmGate() async {
        let o = observation()
        let rig = Rig()
        rig.resolver = ObservationResolver(current: { o })
        let outcome = await rig.runner().run(lines: stream(["press \"Send\""]))
        XCTAssertEqual(outcome, .finished([]))
        XCTAssertEqual(rig.questions, ["Press \"Send\"?"])
        XCTAssertEqual(rig.calls, ["press e1"])
    }
}
