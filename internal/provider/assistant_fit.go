package provider

// AssistantFit is what an account of a provider can do as Persona's assistant (主助手), judged only by the
// capabilities the provider offers. Everything it says no to is a limit the owner is told about.
type AssistantFit struct {
	// Usable: the account can hold an assistant conversation. A provider whose start has to be checked first
	// (StartChecker) runs jobs bound to a repository and an environment, which a chat message must not start: it needs
	// conversations of another kind (AssistantChatter).
	Usable bool `json:"usable"`
	// NativeTools: tool calls come as structured data. Without it a call is text in a reply, which is the service's
	// content and no authorization: the owner confirms each one.
	NativeTools bool `json:"native_tools"`
	// TurnSignal: the service says when it is working. Without it a reply counts as finished once it stays quiet.
	TurnSignal bool `json:"turn_signal"`
	// Interrupt: a turn can be stopped at the service. Without it Persona only stops waiting.
	Interrupt bool `json:"interrupt"`
	// NewChats: each conversation gets one of its own at the service. Without it they share the account's existing one.
	NewChats bool `json:"new_chats"`
	// Cloud: conversations are the service's cloud agents (AssistantChatter). Replies show while they are written,
	// pictures can be sent, and the agent runs commands on its own cloud machine without asking the owner.
	Cloud bool `json:"cloud,omitempty"`
}

// FitAssistant judges a by its capabilities.
func FitAssistant(a Adapter) AssistantFit {
	if a == nil {
		return AssistantFit{}
	}
	_, job := As[StartChecker](a, CapStart)
	_, tools := As[ToolCaller](a, CapTools)
	_, live := As[LiveStater](a, CapLiveState)
	_, turn := As[TurnStater](a, CapTurnState)
	_, stop := As[Interrupter](a, CapInterrupt)
	if _, ok := As[AssistantChatter](a, CapAssistantChat); ok {
		return AssistantFit{Usable: true, TurnSignal: true, Interrupt: true, NewChats: true, Cloud: true}
	}
	return AssistantFit{Usable: !job, NativeTools: tools, TurnSignal: live || turn, Interrupt: stop, NewChats: CanStart(a)}
}
