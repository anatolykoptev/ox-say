import XCTest
@testable import DictationCore

/// Finding the agent chat a task is handed to. Synthetic trees only: no app, no live
/// Accessibility call, no real tab names.
final class AgentChatTests: XCTestCase {
    private final class FakeTree: AXNodeSource {
        var nodes: [Int: AXNodeRead<Int>] = [:]
        private var next = 1

        func read(_ element: Int) -> AXNodeRead<Int>? { nodes[element] }

        @discardableResult
        func add(_ role: String, _ title: String? = nil, description: String? = nil, value: String? = nil,
                 frame: CGRect? = CGRect(x: 10, y: 10, width: 50, height: 20), children: [Int] = [],
                 subrole: String? = nil) -> Int {
            let id = next
            next += 1
            nodes[id] = AXNodeRead(role: role, title: title, description: description, value: value,
                                   frame: frame, children: children, subrole: subrole)
            return id
        }

        /// A chat panel: web area titled `title` holding a "Message input" text area and a model picker.
        func chat(_ title: String, input: String = "Message input", visible: Bool = true) -> (panel: Int, input: Int) {
            let frame: CGRect? = visible ? CGRect(x: 10, y: 10, width: 50, height: 20)
                                         : CGRect(x: 5000, y: 5000, width: 50, height: 20)
            let field = add("AXTextArea", description: input, frame: frame)
            let picker = add("AXComboBox", description: "Switch model or effort", frame: frame)
            let panel = add("AXWebArea", title, frame: frame, children: [picker, field])
            return (panel, field)
        }

        func window(children: [Int]) -> Int {
            add("AXWindow", "Editor", frame: CGRect(x: 0, y: 0, width: 300, height: 400), children: children)
        }
    }

    private func scan(_ t: FakeTree, root: Int, focused: Int? = nil) -> AgentChatScan<Int> {
        AgentChatLocator.locate(source: t, root: root, focusedElement: focused,
                                idOf: { "e\($0)" }, now: { 0 })
    }

    private func locate(_ t: FakeTree, root: Int, focused: Int? = nil) -> [AgentChat<Int>] {
        scan(t, root: root, focused: focused).chats
    }

    /// The live VS Code shape: an AXGroup described with the chat title holds an AXWebArea
    /// with no label of its own, which holds the picker and the input.
    private func liveChat(_ t: FakeTree, _ title: String, visible: Bool = true) -> (group: Int, input: Int) {
        let frame = visible ? CGRect(x: 10, y: 10, width: 50, height: 20) : CGRect(x: 5000, y: 5000, width: 50, height: 20)
        let field = t.add("AXTextArea", description: "Message input", frame: frame)
        let picker = t.add("AXComboBox", description: "Switch model or effort", frame: frame)
        let web = t.add("AXWebArea", frame: frame, children: [picker, field])
        return (t.add("AXGroup", description: title, frame: frame, children: [web]), field)
    }

    private func tab(_ t: FakeTree, _ description: String, visible: Bool = true) -> Int {
        t.add("AXRadioButton", description: description,
              frame: visible ? CGRect(x: 20, y: 0, width: 60, height: 10) : CGRect(x: 5000, y: 0, width: 60, height: 10))
    }

    /// 4 chats in 3 tabs: two chats share the tab "alpha-svc"; one more is hidden.
    private func fourChats() -> (FakeTree, Int, [Int]) {
        let t = FakeTree()
        let a1 = t.chat("alpha-svc")
        let a2 = t.chat("alpha-svc")
        let b = t.chat("Беседа ёжик")
        let c = t.chat("gamma_tool", visible: false)
        let root = t.window(children: [a1.panel, a2.panel, b.panel, c.panel])
        return (t, root, [a1.input, a2.input, b.input, c.input])
    }

    func testFindsEveryChatInputAndNothingElse() {
        let (t, root, inputs) = fourChats()
        let chats = locate(t, root: root)
        XCTAssertEqual(chats.map(\.element), inputs)
        XCTAssertEqual(chats.map(\.title), ["alpha-svc", "alpha-svc", "Беседа ёжик", "gamma_tool"])
        XCTAssertEqual(chats.map(\.kind), Array(repeating: AgentChatKind.claudeCode, count: 4))
        XCTAssertEqual(chats.map(\.isVisible), [true, true, true, false])
    }

    func testFocusedChatIsMarked() {
        let (t, root, inputs) = fourChats()
        let chats = locate(t, root: root, focused: inputs[2])
        XCTAssertEqual(chats.map(\.isFocused), [false, false, true, false])
    }

    func testTableIsData() {
        // A second agent's input is added by a table row, not by code.
        let t = FakeTree()
        let field = t.add("AXTextField", description: "Ask the agent")
        let panel = t.add("AXGroup", "helper", children: [field])
        let root = t.window(children: [panel])
        XCTAssertTrue(locate(t, root: root).isEmpty)
        let table = AgentChatPattern.standard + [AgentChatPattern(role: "AXTextField", label: "Ask the agent", kind: .generic)]
        let chats = AgentChatLocator.locate(source: t, root: root, focusedElement: nil, patterns: table,
                                            idOf: { "e\($0)" }, now: { 0 }).chats
        XCTAssertEqual(chats.map(\.kind), [.generic])
        XCTAssertEqual(chats.map(\.title), ["helper"])
    }

    func testTypedTextDoesNotHideTheLabel() {
        // The value of a text area is what the user typed; the label is the description.
        let t = FakeTree()
        let field = t.add("AXTextArea", description: "Message input", value: "half-written reply")
        let panel = t.add("AXWebArea", "alpha-svc", children: [field])
        let root = t.window(children: [panel])
        XCTAssertEqual(locate(t, root: root).count, 1)
    }

    // MARK: match

    func testMatchFoundIgnoresCaseSeparatorsAndYo() {
        let (t, root, _) = fourChats()
        let chats = locate(t, root: root)
        for spoken in ["Беседа ЕЖИК", "беседа ежик", "БЕСЕДА  ёжик"] {
            guard case .found(let chat) = AgentChatLocator.match(name: spoken, in: chats) else {
                return XCTFail("\(spoken) not found")
            }
            XCTAssertEqual(chat.title, "Беседа ёжик")
        }
        guard case .found(let tool) = AgentChatLocator.match(name: "gamma tool", in: chats) else {
            return XCTFail("separator tolerance")
        }
        XCTAssertEqual(tool.title, "gamma_tool")
    }

    func testMatchToleratesOxSayVersusOxDashSay() {
        let t = FakeTree()
        let c = t.chat("ox-say")
        let root = t.window(children: [c.panel])
        let chats = locate(t, root: root)
        for spoken in ["ox say", "ox-say", "OxSay", "ox_say"] {
            guard case .found = AgentChatLocator.match(name: spoken, in: chats) else {
                return XCTFail("\(spoken)")
            }
        }
    }

    func testMatchContains() {
        let (t, root, _) = fourChats()
        guard case .found(let chat) = AgentChatLocator.match(name: "gamma", in: locate(t, root: root)) else {
            return XCTFail()
        }
        XCTAssertEqual(chat.title, "gamma_tool")
    }

    func testAmbiguousWhenTwoChatsShareTheTab() {
        let (t, root, _) = fourChats()
        XCTAssertEqual(AgentChatLocator.match(name: "alpha", in: locate(t, root: root)),
                       .ambiguous(["alpha-svc", "alpha-svc"]))
    }

    func testAmbiguousAcrossDifferentTabs() {
        let t = FakeTree()
        let a = t.chat("ox-say api")
        let b = t.chat("ox-say ui")
        let root = t.window(children: [a.panel, b.panel])
        XCTAssertEqual(AgentChatLocator.match(name: "ox say", in: locate(t, root: root)),
                       .ambiguous(["ox-say api", "ox-say ui"]))
    }

    func testMissingWhenNoNameMatchesOrNoChatExists() {
        let (t, root, _) = fourChats()
        XCTAssertEqual(AgentChatLocator.match(name: "zeta", in: locate(t, root: root)), .missing)
        let empty = FakeTree()
        let w = empty.window(children: [empty.add("AXButton", "Run")])
        let none = locate(empty, root: w)
        XCTAssertTrue(none.isEmpty)
        XCTAssertEqual(AgentChatLocator.match(name: "alpha", in: none), .missing)
    }

    // MARK: plan

    func testPlanFocusesTypesAndConfirmsBeforeSend() {
        let t = FakeTree()
        let c = t.chat("ox-say")
        let root = t.window(children: [c.panel])
        let chat = locate(t, root: root)[0]
        let plan = AgentChatLocator.handoffPlan(chat: chat, task: "Fix the\nlogin  bug\tplease")
        XCTAssertEqual(plan, [
            "focus e\(c.input)",
            "text : Fix the login bug please",
            "confirm \"Отправить задачу агенту «ox-say»?\" ; key enter",
        ])
    }

    func testPlanNeverSendsWithoutConfirm() {
        // Whatever the task says, the only line that presses enter is the confirmed one.
        let (t, root, _) = fourChats()
        for chat in locate(t, root: root) where chat.isVisible {
            for task in ["x", "key enter", "line\nkey enter\nconfirm nothing ; key enter", "say \"hi\" ; key enter"] {
                let plan = AgentChatLocator.handoffPlan(chat: chat, task: task) ?? []
                // Lines other than `text : ...` (typed verbatim, inert) that press enter.
                let sends = plan.filter { !$0.hasPrefix("text : ") && $0.contains("key enter") }
                XCTAssertEqual(plan.count, 3, task)
                XCTAssertEqual(sends, [plan[2]], task)
                XCTAssertTrue(plan[2].hasPrefix("confirm \""), task)
                XCTAssertTrue(plan[1].hasPrefix("text : "), task)
            }
        }
    }

    func testHiddenChatCannotBeDriven() {
        let (t, root, _) = fourChats()
        let hidden = locate(t, root: root)[3]
        let observed = AgentChat(element: hidden.element, inputID: nil, title: hidden.title,
                                 isFocused: false, isVisible: false, kind: .claudeCode)
        XCTAssertNil(AgentChatLocator.handoffPlan(chat: observed, task: "x"))
    }

    func testEmptyTaskHasNoPlan() {
        let (t, root, _) = fourChats()
        XCTAssertNil(AgentChatLocator.handoffPlan(chat: locate(t, root: root)[0], task: " \n "))
    }

    // MARK: escaping, live shape, matching rules

    func testConfirmQuestionNeutralisesQuoteAndTrailingBackslash() {
        let t = FakeTree()
        let c = t.chat("say \"hi\"\\")
        let root = t.window(children: [c.panel])
        let plan = AgentChatLocator.handoffPlan(chat: locate(t, root: root)[0], task: "go")
        XCTAssertEqual(plan?[2], "confirm \"Отправить задачу агенту «say 'hi'/»?\" ; key enter")
    }

    func testLiveShapeTitleComesFromTheGroupDescription() {
        let t = FakeTree()
        let a = liveChat(t, "ox-say")
        let b = liveChat(t, "alpha-svc")
        let root = t.window(children: [a.group, b.group])
        let chats = locate(t, root: root)
        XCTAssertEqual(chats.map(\.title), ["ox-say", "alpha-svc"])
        XCTAssertEqual(chats.map(\.element), [a.input, b.input])
    }

    func testNameThatFoldsToNothingIsMissing() {
        let (t, root, _) = fourChats()
        for spoken in ["", "  ", " - _ "] {
            XCTAssertEqual(AgentChatLocator.match(name: spoken, in: locate(t, root: root)), .missing, spoken)
        }
    }

    func testVisibleChatWinsOverHiddenOneWithTheSameTitle() {
        let t = FakeTree()
        let shown = liveChat(t, "ox-say")
        let hidden = liveChat(t, "ox-say", visible: false)
        let root = t.window(children: [hidden.group, shown.group])
        guard case .found(let chat) = AgentChatLocator.match(name: "ox say", in: locate(t, root: root)) else {
            return XCTFail("visible one should win")
        }
        XCTAssertEqual(chat.element, shown.input)
    }

    func testTwoHiddenChatsWithTheSameTitleStayAmbiguous() {
        let t = FakeTree()
        let a = liveChat(t, "ox-say", visible: false)
        let b = liveChat(t, "ox-say", visible: false)
        let root = t.window(children: [a.group, b.group])
        XCTAssertEqual(AgentChatLocator.match(name: "ox-say", in: locate(t, root: root)),
                       .ambiguous(["ox-say", "ox-say"]))
    }

    // MARK: bringing a background chat to front

    func testHiddenChatIsRevealedThroughItsEditorTab() {
        let t = FakeTree()
        let shown = liveChat(t, "alpha-svc")
        let hidden = liveChat(t, "ox-say", visible: false)
        let otherTab = tab(t, "ox-say-api, Editor Group 1")
        let wanted = tab(t, "ox-say, Editor Group 2")
        let root = t.window(children: [otherTab, wanted, shown.group, hidden.group])
        let s = scan(t, root: root)
        let chat = s.chats[1]
        XCTAssertFalse(chat.isVisible)
        XCTAssertEqual(AgentChatLocator.handoff(chat: chat, task: "go", tabs: s.tabs),
                       .reveal(press: "press e\(wanted)", settle: AgentChatLocator.settleSeconds))
    }

    func testRevealNeedsAMatchingVisibleTab() {
        let t = FakeTree()
        let hidden = liveChat(t, "ox-say", visible: false)
        let lookalike = tab(t, "ox-say-api, Editor Group 1")
        let offscreen = tab(t, "ox-say, Editor Group 1", visible: false)
        let root = t.window(children: [lookalike, offscreen, hidden.group])
        let s = scan(t, root: root)
        XCTAssertEqual(AgentChatLocator.handoff(chat: s.chats[0], task: "go", tabs: s.tabs), .unreachable)
        XCTAssertEqual(AgentChatLocator.handoff(chat: s.chats[0], task: "go", tabs: []), .unreachable)
    }

    func testVisibleChatIsSentDirectlyAndEmptyTaskIsUnreachable() {
        let t = FakeTree()
        let c = liveChat(t, "ox-say")
        let root = t.window(children: [c.group])
        let s = scan(t, root: root)
        XCTAssertEqual(AgentChatLocator.handoff(chat: s.chats[0], task: "go", tabs: s.tabs),
                       .send(AgentChatLocator.handoffPlan(chat: s.chats[0], task: "go") ?? []))
        XCTAssertEqual(AgentChatLocator.handoff(chat: s.chats[0], task: " ", tabs: s.tabs), .unreachable)
    }

    // MARK: one walk

    func testObservationWalkAlreadyCarriesTheChats() {
        let t = FakeTree()
        let a = liveChat(t, "ox-say")
        let b = liveChat(t, "alpha-svc", visible: false)
        let wanted = tab(t, "alpha-svc, Editor Group 1")
        let root = t.window(children: [wanted, a.group, b.group])
        let o = CommandObservation.build(source: t, appName: "Editor", windows: [root], focusedWindow: root,
                                         focusedElement: a.input, selectedText: nil, now: { 0 })
        XCTAssertEqual(o.agent.chats.map(\.title), ["ox-say", "alpha-svc"])
        XCTAssertEqual(o.agent.chats.map(\.isFocused), [true, false])
        XCTAssertEqual(o.agent.chats[0].inputID.flatMap { o.element(forID: $0) }, a.input)
        XCTAssertNil(o.agent.chats[1].inputID)
        XCTAssertEqual(o.agent.tabs.first?.inputID.flatMap { o.element(forID: $0) }, wanted)
    }

    // MARK: reading the reply back

    /// The live Claude Code layout: titled group > web area > session region with one article per
    /// turn ("You" / "Claude", plus a header article), text in nested groups; the input form is a sibling.
    private func replyChat(_ t: FakeTree, turns: [(String, [String])]) -> AgentChat<Int> {
        func article(_ who: String, _ texts: [String]) -> Int {
            let inner = t.add("AXGroup", children: texts.map { t.add("AXStaticText", value: $0) })
            return t.add("AXGroup", description: who, children: [t.add("AXGroup", children: [inner])],
                         subrole: "AXDocumentArticle")
        }
        let header = article("Claude Code", ["header text"])
        let region = t.add("AXGroup", description: "Claude Code session",
                           children: [header] + turns.map { article($0.0, $0.1) }, subrole: "AXLandmarkRegion")
        let input = t.add("AXTextArea", description: "Message input", value: "draft")
        let form = t.add("AXGroup", children: [input], subrole: "AXLandmarkForm")
        let web = t.add("AXWebArea", children: [t.add("AXGroup", children: [region, form])])
        let group = t.add("AXGroup", description: "ox-say", children: [web])
        return locate(t, root: t.window(children: [group]))[0]
    }

    func testReadReplyTakesAgentTurnsAfterTheLastUserTurn() {
        let t = FakeTree()
        let chat = replyChat(t, turns: [("You", ["q1"]), ("Claude", ["old answer"]), ("You", ["q2"]),
                                        ("Claude", ["part one", "line  two"]), ("Claude", ["part three"])])
        XCTAssertEqual(AgentChatLocator.readReply(source: t, chat: chat, now: { 0 }),
                       AgentReply(text: "part one\nline two\npart three", truncated: false, answeredAfterLastUser: true))
    }

    func testReadReplyIsNilUntilTheAgentAnswersTheLastUserTurn() {
        let t = FakeTree()
        let chat = replyChat(t, turns: [("You", ["q1"]), ("Claude", ["old answer"]), ("You", ["q2"])])
        XCTAssertNil(AgentChatLocator.readReply(source: t, chat: chat, now: { 0 }))
    }

    func testReadReplyWithNoUserTurnIsFlagged() {
        let t = FakeTree()
        let chat = replyChat(t, turns: [("Claude", ["hello"])])
        XCTAssertEqual(AgentChatLocator.readReply(source: t, chat: chat, now: { 0 }),
                       AgentReply(text: "hello", truncated: false, answeredAfterLastUser: false))
    }

    func testReadReplyIsCapped() {
        let t = FakeTree()
        let chat = replyChat(t, turns: [("You", ["q"]), ("Claude", [String(repeating: "x", count: 50)])])
        XCTAssertEqual(AgentChatLocator.readReply(source: t, chat: chat, maxCharacters: 10, now: { 0 }),
                       AgentReply(text: String(repeating: "x", count: 10), truncated: true, answeredAfterLastUser: true))
    }

    func testReadReplyIgnoresArticlesOutsideTheSessionRegion() {
        let t = FakeTree()
        let stray = t.add("AXGroup", description: "Claude", children: [t.add("AXStaticText", value: "stray")],
                          subrole: "AXDocumentArticle")
        let input = t.add("AXTextArea", description: "Message input")
        let group = t.add("AXGroup", description: "ox-say", children: [stray, input])
        let chat = locate(t, root: t.window(children: [group]))[0]
        XCTAssertNil(AgentChatLocator.readReply(source: t, chat: chat, now: { 0 }))
    }

    func testReadReplyIsNilWithoutTextOrPanel() {
        let t = FakeTree()
        let c = t.chat("ox-say")
        let root = t.window(children: [c.panel])
        let chat = locate(t, root: root)[0]
        XCTAssertNil(AgentChatLocator.readReply(source: t, chat: chat, now: { 0 }))
        var detached = chat
        detached.panel = nil
        XCTAssertNil(AgentChatLocator.readReply(source: t, chat: detached, now: { 0 }))
    }

    // MARK: truncated titles

    private func twoTruncated() -> (FakeTree, Int) {
        let t = FakeTree()
        let a = liveChat(t, "Refactor the billing mod…")
        let b = liveChat(t, "Refactor the billing mod…")
        let c = liveChat(t, "Short chat")
        return (t, t.window(children: [a.group, b.group, c.group]))
    }

    func testCutTitleFitsASpokenNameThatContinuesIt() {
        let t = FakeTree()
        let a = liveChat(t, "Refactor the billing mod…")
        let b = liveChat(t, "Short chat")
        let chats = locate(t, root: t.window(children: [a.group, b.group]))
        guard case .found(let chat) = AgentChatLocator.match(name: "refactor the billing module tests", in: chats) else {
            return XCTFail("name continues the cut title")
        }
        XCTAssertEqual(chat.element, a.input)
    }

    func testTitleContainingTheSpokenNameStillFits() {
        let t = FakeTree()
        let a = liveChat(t, "Refactor the billing mod…")
        let chats = locate(t, root: t.window(children: [a.group]))
        guard case .found = AgentChatLocator.match(name: "billing", in: chats) else { return XCTFail() }
    }

    func testUncutTitleDoesNotFitALongerName() {
        let t = FakeTree()
        let a = liveChat(t, "ox")
        let chats = locate(t, root: t.window(children: [a.group]))
        XCTAssertEqual(AgentChatLocator.match(name: "ox say api", in: chats), .missing)
    }

    func testCutTitleSharedByTwoChatsIsAmbiguous() {
        let (t, root) = twoTruncated()
        XCTAssertEqual(AgentChatLocator.match(name: "refactor the billing module", in: locate(t, root: root)),
                       .ambiguous(["Refactor the billing mod…", "Refactor the billing mod…"]))
    }

    func testBareEllipsisTitleFitsNothingLonger() {
        let t = FakeTree()
        let a = liveChat(t, "…")
        XCTAssertEqual(AgentChatLocator.match(name: "anything", in: locate(t, root: t.window(children: [a.group]))), .missing)
    }

    func testCutTitleRevealsThroughItsFullTab() {
        let t = FakeTree()
        let hidden = liveChat(t, "Refactor the billing mod…", visible: false)
        let wanted = tab(t, "Refactor the billing module, Editor Group 1")
        let s = scan(t, root: t.window(children: [wanted, hidden.group]))
        XCTAssertEqual(AgentChatLocator.handoff(chat: s.chats[0], task: "go", tabs: s.tabs),
                       .reveal(press: "press e\(wanted)", settle: AgentChatLocator.settleSeconds))
    }

    // MARK: busy

    private func busyPanel(_ t: FakeTree, _ buttonDescription: String, turns: [(String, [String])] = []) -> AgentChat<Int> {
        let button = t.add("AXButton", description: buttonDescription)
        let send = t.add("AXButton", description: "Send message")
        let input = t.add("AXTextArea", description: "Message input")
        func article(_ who: String, _ texts: [String]) -> Int {
            t.add("AXGroup", description: who, children: texts.map { t.add("AXStaticText", value: $0) },
                  subrole: "AXDocumentArticle")
        }
        let region = t.add("AXGroup", description: "Claude Code session", children: turns.map { article($0.0, $0.1) })
        let group = t.add("AXGroup", description: "ox-say", children: [region, button, send, input])
        return locate(t, root: t.window(children: [group]))[0]
    }

    func testChatIsBusyWhileAgentsWork() {
        let t = FakeTree()
        XCTAssertTrue(busyPanel(t, "3 agents · Agents are working · Click to open the agent map").agentBusy)
        let idle = FakeTree()
        XCTAssertFalse(busyPanel(idle, "No agents are working · Click to open the agent map").agentBusy)
    }

    func testReplyCarriesTheBusyFlag() {
        let t = FakeTree()
        let turns = [("You", ["q"]), ("Claude", ["partial"])]
        let chat = busyPanel(t, "2 agents · Agents are working · Click to open the agent map", turns: turns)
        XCTAssertEqual(AgentChatLocator.readReply(source: t, chat: chat, now: { 0 }),
                       AgentReply(text: "partial", truncated: false, answeredAfterLastUser: true, agentBusy: true))
        let idle = FakeTree()
        let done = busyPanel(idle, "No agents are working · Click to open the agent map", turns: turns)
        XCTAssertEqual(AgentChatLocator.readReply(source: idle, chat: done, now: { 0 })?.agentBusy, false)
    }

    // MARK: stale reads, short stems, ambiguous tabs

    func testReadReplyNeverReturnsThePreviousAnswerBeforeTheNewTurnAppears() {
        let before = FakeTree()
        let old = replyChat(before, turns: [("You", ["q1"]), ("Claude", ["a1"])])
        let baseline = AgentChatLocator.userTurnCount(source: before, chat: old, now: { 0 })
        XCTAssertEqual(baseline, 1)
        // Sent, but the new turn is not on screen yet: still the old answer.
        XCTAssertNil(AgentChatLocator.readReply(source: before, chat: old, baselineUserTurns: baseline, now: { 0 }))

        let typed = FakeTree()
        let waiting = replyChat(typed, turns: [("You", ["q1"]), ("Claude", ["a1"]), ("You", ["q2"])])
        XCTAssertNil(AgentChatLocator.readReply(source: typed, chat: waiting, baselineUserTurns: baseline, now: { 0 }))

        let answered = FakeTree()
        let done = replyChat(answered, turns: [("You", ["q1"]), ("Claude", ["a1"]), ("You", ["q2"]), ("Claude", ["a2"])])
        XCTAssertEqual(AgentChatLocator.readReply(source: answered, chat: done, baselineUserTurns: baseline, now: { 0 })?.text, "a2")
    }

    func testReadReplyKeepsOnlyTheLastTurnsText() {
        let t = FakeTree()
        let chat = replyChat(t, turns: [("You", ["q1"]), ("Claude", [String(repeating: "x", count: 5000)]),
                                        ("You", ["q2"]), ("Claude", ["short"])])
        XCTAssertEqual(AgentChatLocator.readReply(source: t, chat: chat, now: { 0 }),
                       AgentReply(text: "short", truncated: false, answeredAfterLastUser: true))
    }

    func testCutStemUnderEightCharactersMatchesNothingLonger() {
        let t = FakeTree()
        let a = liveChat(t, "Fix bug…")
        let b = liveChat(t, "Refactor…")
        let chats = locate(t, root: t.window(children: [a.group, b.group]))
        XCTAssertEqual(AgentChatLocator.match(name: "fix bug in the parser", in: chats), .missing)
        guard case .found(let chat) = AgentChatLocator.match(name: "refactor the module", in: chats) else {
            return XCTFail("8 characters is enough")
        }
        XCTAssertEqual(chat.element, b.input)
    }

    func testTwoVisibleTabsForOneTitleAreNeverGuessed() {
        let t = FakeTree()
        let hidden = liveChat(t, "ox-say", visible: false)
        let first = tab(t, "ox-say, Editor Group 1")
        let second = tab(t, "ox-say, Editor Group 2")
        let s = scan(t, root: t.window(children: [first, second, hidden.group]))
        XCTAssertEqual(AgentChatLocator.handoff(chat: s.chats[0], task: "go", tabs: s.tabs), .unreachable)
    }
}
