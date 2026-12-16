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
                 frame: CGRect? = CGRect(x: 10, y: 10, width: 50, height: 20), children: [Int] = []) -> Int {
            let id = next
            next += 1
            nodes[id] = AXNodeRead(role: role, title: title, description: description, value: value,
                                   frame: frame, children: children)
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

    private func locate(_ t: FakeTree, root: Int, focused: Int? = nil) -> [AgentChat<Int>] {
        AgentChatLocator.locate(source: t, root: root, focusedElement: focused,
                                idOf: { "e\($0)" }, now: { 0 })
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
                                            idOf: { "e\($0)" }, now: { 0 })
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
}
