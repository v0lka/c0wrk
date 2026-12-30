export namespace backend {
	
	export class AgentDescriptorDTO {
	    name: string;
	    description: string;
	    model?: string;
	
	    static createFrom(source: any = {}) {
	        return new AgentDescriptorDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.description = source["description"];
	        this.model = source["model"];
	    }
	}
	export class AnswerPresentationResponse {
	    session_id: string;
	    presentations: session.AnswerPresentationRecord[];
	    presentation?: session.AnswerPresentationRecord;
	
	    static createFrom(source: any = {}) {
	        return new AnswerPresentationResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.session_id = source["session_id"];
	        this.presentations = this.convertValues(source["presentations"], session.AnswerPresentationRecord);
	        this.presentation = this.convertValues(source["presentation"], session.AnswerPresentationRecord);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class AnswerPresentationSettingsResponse {
	    enabled: boolean;
	
	    static createFrom(source: any = {}) {
	        return new AnswerPresentationSettingsResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.enabled = source["enabled"];
	    }
	}
	export class BlackboardAttachmentResponse {
	    id: string;
	    original_name: string;
	    format: string;
	    size_bytes: number;
	    attached_at: string;
	
	    static createFrom(source: any = {}) {
	        return new BlackboardAttachmentResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.original_name = source["original_name"];
	        this.format = source["format"];
	        this.size_bytes = source["size_bytes"];
	        this.attached_at = source["attached_at"];
	    }
	}
	export class BlackboardFactResponse {
	    keywords: string[];
	    content: string;
	    author: string;
	
	    static createFrom(source: any = {}) {
	        return new BlackboardFactResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.keywords = source["keywords"];
	        this.content = source["content"];
	        this.author = source["author"];
	    }
	}
	export class BlackboardPlanStepResponse {
	    id: string;
	    summary: string;
	    description: string;
	    depends_on: string[];
	
	    static createFrom(source: any = {}) {
	        return new BlackboardPlanStepResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.summary = source["summary"];
	        this.description = source["description"];
	        this.depends_on = source["depends_on"];
	    }
	}
	export class BlackboardPlanResponse {
	    steps: BlackboardPlanStepResponse[];
	
	    static createFrom(source: any = {}) {
	        return new BlackboardPlanResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.steps = this.convertValues(source["steps"], BlackboardPlanStepResponse);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class BlackboardReflectionResponse {
	    summary: string;
	    hypotheses?: string[];
	    suggested_action?: string;
	    reasoning?: string;
	    failure_analysis?: string;
	    root_cause?: string;
	    action_plan?: string;
	    timestamp: string;
	
	    static createFrom(source: any = {}) {
	        return new BlackboardReflectionResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.summary = source["summary"];
	        this.hypotheses = source["hypotheses"];
	        this.suggested_action = source["suggested_action"];
	        this.reasoning = source["reasoning"];
	        this.failure_analysis = source["failure_analysis"];
	        this.root_cause = source["root_cause"];
	        this.action_plan = source["action_plan"];
	        this.timestamp = source["timestamp"];
	    }
	}
	export class BlackboardStepResponse {
	    step_id: string;
	    summary: string;
	    error?: string;
	
	    static createFrom(source: any = {}) {
	        return new BlackboardStepResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.step_id = source["step_id"];
	        this.summary = source["summary"];
	        this.error = source["error"];
	    }
	}
	export class BlackboardStateResponse {
	    task_id: string;
	    session_id: string;
	    status: string;
	    original_request: string;
	    plan?: BlackboardPlanResponse;
	    step_results: Record<string, BlackboardStepResponse>;
	    reflections: BlackboardReflectionResponse[];
	    facts: BlackboardFactResponse[];
	    attachments: BlackboardAttachmentResponse[];
	    final_output?: string;
	
	    static createFrom(source: any = {}) {
	        return new BlackboardStateResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.task_id = source["task_id"];
	        this.session_id = source["session_id"];
	        this.status = source["status"];
	        this.original_request = source["original_request"];
	        this.plan = this.convertValues(source["plan"], BlackboardPlanResponse);
	        this.step_results = this.convertValues(source["step_results"], BlackboardStepResponse, true);
	        this.reflections = this.convertValues(source["reflections"], BlackboardReflectionResponse);
	        this.facts = this.convertValues(source["facts"], BlackboardFactResponse);
	        this.attachments = this.convertValues(source["attachments"], BlackboardAttachmentResponse);
	        this.final_output = source["final_output"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class CapabilityModesInfo {
	    chat_mode: string;
	    code_mode: string;
	
	    static createFrom(source: any = {}) {
	        return new CapabilityModesInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.chat_mode = source["chat_mode"];
	        this.code_mode = source["code_mode"];
	    }
	}
	export class CapabilitiesInfo {
	    skills: Record<string, CapabilityModesInfo>;
	    agents: Record<string, CapabilityModesInfo>;
	    mcp: Record<string, CapabilityModesInfo>;
	
	    static createFrom(source: any = {}) {
	        return new CapabilitiesInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.skills = this.convertValues(source["skills"], CapabilityModesInfo, true);
	        this.agents = this.convertValues(source["agents"], CapabilityModesInfo, true);
	        this.mcp = this.convertValues(source["mcp"], CapabilityModesInfo, true);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class ChatGPTAuthStatusResponse {
	    signed_in: boolean;
	    email?: string;
	    account_id?: string;
	    expires_at?: string;
	    mode: string;
	    in_flight: boolean;
	    last_error?: string;
	
	    static createFrom(source: any = {}) {
	        return new ChatGPTAuthStatusResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.signed_in = source["signed_in"];
	        this.email = source["email"];
	        this.account_id = source["account_id"];
	        this.expires_at = source["expires_at"];
	        this.mode = source["mode"];
	        this.in_flight = source["in_flight"];
	        this.last_error = source["last_error"];
	    }
	}
	export class ChatGPTModelPresetEntry {
	    name: string;
	    context_window?: number;
	    output_limit?: number;
	    reasoning?: boolean;
	
	    static createFrom(source: any = {}) {
	        return new ChatGPTModelPresetEntry(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.context_window = source["context_window"];
	        this.output_limit = source["output_limit"];
	        this.reasoning = source["reasoning"];
	    }
	}
	export class ChatGPTModelPresetResponse {
	    models: ChatGPTModelPresetEntry[];
	
	    static createFrom(source: any = {}) {
	        return new ChatGPTModelPresetResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.models = this.convertValues(source["models"], ChatGPTModelPresetEntry);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ChatGPTSignInResponse {
	    auth_url: string;
	
	    static createFrom(source: any = {}) {
	        return new ChatGPTSignInResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.auth_url = source["auth_url"];
	    }
	}
	export class CommandDescriptorDTO {
	    name: string;
	    description: string;
	    agent: string;
	    model: string;
	    template: string;
	
	    static createFrom(source: any = {}) {
	        return new CommandDescriptorDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.description = source["description"];
	        this.agent = source["agent"];
	        this.model = source["model"];
	        this.template = source["template"];
	    }
	}
	export class CommitSuppression {
	    hooks?: string[];
	    signing_repo?: boolean;
	    signing_global?: boolean;
	    repo_root?: string;
	
	    static createFrom(source: any = {}) {
	        return new CommitSuppression(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.hooks = source["hooks"];
	        this.signing_repo = source["signing_repo"];
	        this.signing_global = source["signing_global"];
	        this.repo_root = source["repo_root"];
	    }
	}
	export class CommitResult {
	    sha?: string;
	    output?: string;
	    suppressed?: CommitSuppression;
	
	    static createFrom(source: any = {}) {
	        return new CommitResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.sha = source["sha"];
	        this.output = source["output"];
	        this.suppressed = this.convertValues(source["suppressed"], CommitSuppression);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class ReasoningInfo {
	    options: string[];
	    default: string;
	
	    static createFrom(source: any = {}) {
	        return new ReasoningInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.options = source["options"];
	        this.default = source["default"];
	    }
	}
	export class ModelInfo {
	    name: string;
	    provider: string;
	    family: string;
	    vision: boolean;
	    reasoning?: ReasoningInfo;
	
	    static createFrom(source: any = {}) {
	        return new ModelInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.provider = source["provider"];
	        this.family = source["family"];
	        this.vision = source["vision"];
	        this.reasoning = this.convertValues(source["reasoning"], ReasoningInfo);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ConfigProviderFull {
	    api_key: string;
	    base_url?: string;
	    models: string[];
	    tls_fingerprint?: string;
	    proxy_url?: string;
	    auto_retry_seconds?: number;
	    timeout_class?: string;
	    auth_mode?: string;
	    auth_region?: string;
	
	    static createFrom(source: any = {}) {
	        return new ConfigProviderFull(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.api_key = source["api_key"];
	        this.base_url = source["base_url"];
	        this.models = source["models"];
	        this.tls_fingerprint = source["tls_fingerprint"];
	        this.proxy_url = source["proxy_url"];
	        this.auto_retry_seconds = source["auto_retry_seconds"];
	        this.timeout_class = source["timeout_class"];
	        this.auth_mode = source["auth_mode"];
	        this.auth_region = source["auth_region"];
	    }
	}
	export class ConfigLLMResponse {
	    default_model: string;
	    anthropic: Record<string, ConfigProviderFull>;
	    openai_compatible: Record<string, ConfigProviderFull>;
	    anthropic_compatible: Record<string, ConfigProviderFull>;
	    chatgpt: Record<string, ConfigProviderFull>;
	    kimi: Record<string, ConfigProviderFull>;
	    all_models: ModelInfo[];
	    models_ready: boolean;
	    service_models?: Record<string, string>;
	    auto_retry_max_seconds: number;
	
	    static createFrom(source: any = {}) {
	        return new ConfigLLMResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.default_model = source["default_model"];
	        this.anthropic = this.convertValues(source["anthropic"], ConfigProviderFull, true);
	        this.openai_compatible = this.convertValues(source["openai_compatible"], ConfigProviderFull, true);
	        this.anthropic_compatible = this.convertValues(source["anthropic_compatible"], ConfigProviderFull, true);
	        this.chatgpt = this.convertValues(source["chatgpt"], ConfigProviderFull, true);
	        this.kimi = this.convertValues(source["kimi"], ConfigProviderFull, true);
	        this.all_models = this.convertValues(source["all_models"], ModelInfo);
	        this.models_ready = source["models_ready"];
	        this.service_models = source["service_models"];
	        this.auto_retry_max_seconds = source["auto_retry_max_seconds"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class VectorIndexSettingsResponse {
	    execution_provider: string;
	    device_id: number;
	    enabled: boolean;
	    exclude_patterns: string[];
	    index_submodules: boolean;
	    respect_gitignore: boolean;
	    respect_aiignore: boolean;
	
	    static createFrom(source: any = {}) {
	        return new VectorIndexSettingsResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.execution_provider = source["execution_provider"];
	        this.device_id = source["device_id"];
	        this.enabled = source["enabled"];
	        this.exclude_patterns = source["exclude_patterns"];
	        this.index_submodules = source["index_submodules"];
	        this.respect_gitignore = source["respect_gitignore"];
	        this.respect_aiignore = source["respect_aiignore"];
	    }
	}
	export class SidebarPackSettingsResponse {
	    enabled: boolean;
	
	    static createFrom(source: any = {}) {
	        return new SidebarPackSettingsResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.enabled = source["enabled"];
	    }
	}
	export class PromptSuggestionsSettingsResponse {
	    enabled: boolean;
	
	    static createFrom(source: any = {}) {
	        return new PromptSuggestionsSettingsResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.enabled = source["enabled"];
	    }
	}
	export class ModelProfilesSettingsResponse {
	    enabled: boolean;
	    essential_tools_enabled: boolean;
	    active_profile?: string;
	    resolved_profile_id?: string;
	    suggested_profile_id?: string;
	
	    static createFrom(source: any = {}) {
	        return new ModelProfilesSettingsResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.enabled = source["enabled"];
	        this.essential_tools_enabled = source["essential_tools_enabled"];
	        this.active_profile = source["active_profile"];
	        this.resolved_profile_id = source["resolved_profile_id"];
	        this.suggested_profile_id = source["suggested_profile_id"];
	    }
	}
	export class ExperimentalSettingsResponse {
	    enabled: boolean;
	
	    static createFrom(source: any = {}) {
	        return new ExperimentalSettingsResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.enabled = source["enabled"];
	    }
	}
	export class ProxySettingsResponse {
	    enabled: boolean;
	    url: string;
	    bypass_list: string[];
	    tls_cert_dir: string;
	
	    static createFrom(source: any = {}) {
	        return new ProxySettingsResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.enabled = source["enabled"];
	        this.url = source["url"];
	        this.bypass_list = source["bypass_list"];
	        this.tls_cert_dir = source["tls_cert_dir"];
	    }
	}
	export class ConfigSearchResp {
	    provider: string;
	    api_key: string;
	    base_url: string;
	
	    static createFrom(source: any = {}) {
	        return new ConfigSearchResp(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.provider = source["provider"];
	        this.api_key = source["api_key"];
	        this.base_url = source["base_url"];
	    }
	}
	export class ConfigResponse {
	    loaded: boolean;
	    log_level: string;
	    config_errors: string[];
	    llm: ConfigLLMResponse;
	    search: ConfigSearchResp;
	    proxy: ProxySettingsResponse;
	    experimental: ExperimentalSettingsResponse;
	    model_profiles: ModelProfilesSettingsResponse;
	    prompt_suggestions: PromptSuggestionsSettingsResponse;
	    research: SidebarPackSettingsResponse;
	    specs: SidebarPackSettingsResponse;
	    answer_presentation: AnswerPresentationSettingsResponse;
	    vector_index: VectorIndexSettingsResponse;
	
	    static createFrom(source: any = {}) {
	        return new ConfigResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.loaded = source["loaded"];
	        this.log_level = source["log_level"];
	        this.config_errors = source["config_errors"];
	        this.llm = this.convertValues(source["llm"], ConfigLLMResponse);
	        this.search = this.convertValues(source["search"], ConfigSearchResp);
	        this.proxy = this.convertValues(source["proxy"], ProxySettingsResponse);
	        this.experimental = this.convertValues(source["experimental"], ExperimentalSettingsResponse);
	        this.model_profiles = this.convertValues(source["model_profiles"], ModelProfilesSettingsResponse);
	        this.prompt_suggestions = this.convertValues(source["prompt_suggestions"], PromptSuggestionsSettingsResponse);
	        this.research = this.convertValues(source["research"], SidebarPackSettingsResponse);
	        this.specs = this.convertValues(source["specs"], SidebarPackSettingsResponse);
	        this.answer_presentation = this.convertValues(source["answer_presentation"], AnswerPresentationSettingsResponse);
	        this.vector_index = this.convertValues(source["vector_index"], VectorIndexSettingsResponse);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class DiagnosticsDump {
	    path: string;
	    bytes: number;
	    truncated: boolean;
	    trigger: string;
	
	    static createFrom(source: any = {}) {
	        return new DiagnosticsDump(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.path = source["path"];
	        this.bytes = source["bytes"];
	        this.truncated = source["truncated"];
	        this.trigger = source["trigger"];
	    }
	}
	
	export class FileIconResponse {
	    icon: string;
	    icon_color: string;
	
	    static createFrom(source: any = {}) {
	        return new FileIconResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.icon = source["icon"];
	        this.icon_color = source["icon_color"];
	    }
	}
	export class FontFamiliesResponse {
	    available: boolean;
	    families: string[];
	
	    static createFrom(source: any = {}) {
	        return new FontFamiliesResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.available = source["available"];
	        this.families = source["families"];
	    }
	}
	export class FrontendAPILifecycle {
	
	
	    static createFrom(source: any = {}) {
	        return new FrontendAPILifecycle(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	
	    }
	}
	export class GPUDeviceResponse {
	    index: number;
	    name: string;
	    provider: string;
	
	    static createFrom(source: any = {}) {
	        return new GPUDeviceResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.index = source["index"];
	        this.name = source["name"];
	        this.provider = source["provider"];
	    }
	}
	export class GetProviderTLSCertificateRequest {
	    provider: string;
	    base_url?: string;
	    proxy_url?: string;
	
	    static createFrom(source: any = {}) {
	        return new GetProviderTLSCertificateRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.provider = source["provider"];
	        this.base_url = source["base_url"];
	        this.proxy_url = source["proxy_url"];
	    }
	}
	export class GitPanelFocusInfo {
	    path: string;
	    name: string;
	    kind: string;
	    branch?: string;
	    managed: boolean;
	    pinned: boolean;
	    session_id?: string;
	
	    static createFrom(source: any = {}) {
	        return new GitPanelFocusInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.path = source["path"];
	        this.name = source["name"];
	        this.kind = source["kind"];
	        this.branch = source["branch"];
	        this.managed = source["managed"];
	        this.pinned = source["pinned"];
	        this.session_id = source["session_id"];
	    }
	}
	export class GitWorktree {
	    path: string;
	    name: string;
	    kind: string;
	    branch?: string;
	    head: string;
	    detached?: boolean;
	    bare?: boolean;
	    locked?: boolean;
	    prunable?: boolean;
	    managed: boolean;
	    pinned: boolean;
	    session_id?: string;
	    session_name?: string;
	    is_focus: boolean;
	
	    static createFrom(source: any = {}) {
	        return new GitWorktree(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.path = source["path"];
	        this.name = source["name"];
	        this.kind = source["kind"];
	        this.branch = source["branch"];
	        this.head = source["head"];
	        this.detached = source["detached"];
	        this.bare = source["bare"];
	        this.locked = source["locked"];
	        this.prunable = source["prunable"];
	        this.managed = source["managed"];
	        this.pinned = source["pinned"];
	        this.session_id = source["session_id"];
	        this.session_name = source["session_name"];
	        this.is_focus = source["is_focus"];
	    }
	}
	export class GoalDecisionResult {
	    ok: boolean;
	
	    static createFrom(source: any = {}) {
	        return new GoalDecisionResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.ok = source["ok"];
	    }
	}
	export class GroupPolicyResponse {
	    policy: string;
	    blocklist: string[];
	
	    static createFrom(source: any = {}) {
	        return new GroupPolicyResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.policy = source["policy"];
	        this.blocklist = source["blocklist"];
	    }
	}
	export class HypothesisUpdateFields {
	    title?: string;
	    status?: string;
	    result?: string;
	    timebox?: string;
	    decision?: string;
	    statement?: string;
	    verification_criterion?: string;
	    experiment_notes?: string;
	    parents?: string[];
	
	    static createFrom(source: any = {}) {
	        return new HypothesisUpdateFields(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.title = source["title"];
	        this.status = source["status"];
	        this.result = source["result"];
	        this.timebox = source["timebox"];
	        this.decision = source["decision"];
	        this.statement = source["statement"];
	        this.verification_criterion = source["verification_criterion"];
	        this.experiment_notes = source["experiment_notes"];
	        this.parents = source["parents"];
	    }
	}
	export class IndexingSettingsRequest {
	    enabled: boolean;
	    exclude_patterns: string[];
	    index_submodules: boolean;
	    respect_gitignore: boolean;
	    respect_aiignore: boolean;
	
	    static createFrom(source: any = {}) {
	        return new IndexingSettingsRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.enabled = source["enabled"];
	        this.exclude_patterns = source["exclude_patterns"];
	        this.index_submodules = source["index_submodules"];
	        this.respect_gitignore = source["respect_gitignore"];
	        this.respect_aiignore = source["respect_aiignore"];
	    }
	}
	export class KimiAuthStatusResponse {
	    signed_in: boolean;
	    email?: string;
	    expires_at?: string;
	    mode: string;
	    in_flight: boolean;
	    last_error?: string;
	
	    static createFrom(source: any = {}) {
	        return new KimiAuthStatusResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.signed_in = source["signed_in"];
	        this.email = source["email"];
	        this.expires_at = source["expires_at"];
	        this.mode = source["mode"];
	        this.in_flight = source["in_flight"];
	        this.last_error = source["last_error"];
	    }
	}
	export class KimiModelPresetEntry {
	    name: string;
	    context_window?: number;
	    output_limit?: number;
	    reasoning?: boolean;
	
	    static createFrom(source: any = {}) {
	        return new KimiModelPresetEntry(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.context_window = source["context_window"];
	        this.output_limit = source["output_limit"];
	        this.reasoning = source["reasoning"];
	    }
	}
	export class KimiModelPresetResponse {
	    models: KimiModelPresetEntry[];
	
	    static createFrom(source: any = {}) {
	        return new KimiModelPresetResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.models = this.convertValues(source["models"], KimiModelPresetEntry);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class KimiSignInResponse {
	    auth_url: string;
	
	    static createFrom(source: any = {}) {
	        return new KimiSignInResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.auth_url = source["auth_url"];
	    }
	}
	export class ProviderConfigRequest {
	    api_key?: string;
	    base_url?: string;
	    models?: string[];
	    tls_fingerprint?: string;
	    auto_retry_seconds?: number;
	    timeout_class?: string;
	    proxy_url?: string;
	    auth_mode?: string;
	    auth_region?: string;
	
	    static createFrom(source: any = {}) {
	        return new ProviderConfigRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.api_key = source["api_key"];
	        this.base_url = source["base_url"];
	        this.models = source["models"];
	        this.tls_fingerprint = source["tls_fingerprint"];
	        this.auto_retry_seconds = source["auto_retry_seconds"];
	        this.timeout_class = source["timeout_class"];
	        this.proxy_url = source["proxy_url"];
	        this.auth_mode = source["auth_mode"];
	        this.auth_region = source["auth_region"];
	    }
	}
	export class LLMFullConfigRequest {
	    default_model: string;
	    anthropic?: Record<string, ProviderConfigRequest>;
	    openai_compatible?: Record<string, ProviderConfigRequest>;
	    anthropic_compatible?: Record<string, ProviderConfigRequest>;
	    chatgpt?: Record<string, ProviderConfigRequest>;
	    kimi?: Record<string, ProviderConfigRequest>;
	    service_models: Record<string, string>;
	
	    static createFrom(source: any = {}) {
	        return new LLMFullConfigRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.default_model = source["default_model"];
	        this.anthropic = this.convertValues(source["anthropic"], ProviderConfigRequest, true);
	        this.openai_compatible = this.convertValues(source["openai_compatible"], ProviderConfigRequest, true);
	        this.anthropic_compatible = this.convertValues(source["anthropic_compatible"], ProviderConfigRequest, true);
	        this.chatgpt = this.convertValues(source["chatgpt"], ProviderConfigRequest, true);
	        this.kimi = this.convertValues(source["kimi"], ProviderConfigRequest, true);
	        this.service_models = source["service_models"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class LegacyArchiveMigrationFailure {
	    session_id: string;
	    name: string;
	    path: string;
	    error: string;
	
	    static createFrom(source: any = {}) {
	        return new LegacyArchiveMigrationFailure(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.session_id = source["session_id"];
	        this.name = source["name"];
	        this.path = source["path"];
	        this.error = source["error"];
	    }
	}
	export class LegacyArchiveMigrationResult {
	    migrated: number;
	    blocked: number;
	    failed: number;
	    failures: LegacyArchiveMigrationFailure[];
	
	    static createFrom(source: any = {}) {
	        return new LegacyArchiveMigrationResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.migrated = source["migrated"];
	        this.blocked = source["blocked"];
	        this.failed = source["failed"];
	        this.failures = this.convertValues(source["failures"], LegacyArchiveMigrationFailure);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class LegacyArchiveMigrationStatus {
	    candidates: number;
	
	    static createFrom(source: any = {}) {
	        return new LegacyArchiveMigrationStatus(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.candidates = source["candidates"];
	    }
	}
	export class ListProviderModelsRequest {
	    provider: string;
	    api_key?: string;
	    base_url?: string;
	    type?: string;
	    tls_fingerprint?: string;
	    proxy_url?: string;
	
	    static createFrom(source: any = {}) {
	        return new ListProviderModelsRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.provider = source["provider"];
	        this.api_key = source["api_key"];
	        this.base_url = source["base_url"];
	        this.type = source["type"];
	        this.tls_fingerprint = source["tls_fingerprint"];
	        this.proxy_url = source["proxy_url"];
	    }
	}
	export class MCPMentionableServer {
	    name: string;
	    chat_mode: string;
	    code_mode: string;
	
	    static createFrom(source: any = {}) {
	        return new MCPMentionableServer(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.chat_mode = source["chat_mode"];
	        this.code_mode = source["code_mode"];
	    }
	}
	export class MCPServerStatusInfo {
	    name: string;
	    transport: string;
	    connected: boolean;
	    unhealthy: boolean;
	    starting: boolean;
	    tool_count: number;
	    tools: string[];
	    error?: string;
	    protocol_version?: string;
	    chat_mode: string;
	    code_mode: string;
	
	    static createFrom(source: any = {}) {
	        return new MCPServerStatusInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.transport = source["transport"];
	        this.connected = source["connected"];
	        this.unhealthy = source["unhealthy"];
	        this.starting = source["starting"];
	        this.tool_count = source["tool_count"];
	        this.tools = source["tools"];
	        this.error = source["error"];
	        this.protocol_version = source["protocol_version"];
	        this.chat_mode = source["chat_mode"];
	        this.code_mode = source["code_mode"];
	    }
	}
	export class ModelConfigRequest {
	    context_window: number;
	    output_limit: number;
	    tokenizer_type: string;
	    family: string;
	    protocol: string;
	    capabilities?: llm.ModelCapabilities;
	
	    static createFrom(source: any = {}) {
	        return new ModelConfigRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.context_window = source["context_window"];
	        this.output_limit = source["output_limit"];
	        this.tokenizer_type = source["tokenizer_type"];
	        this.family = source["family"];
	        this.protocol = source["protocol"];
	        this.capabilities = this.convertValues(source["capabilities"], llm.ModelCapabilities);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ModelConfigResponse {
	    model: string;
	    context_window: number;
	    output_limit: number;
	    tokenizer_type: string;
	    family: string;
	    protocol: string;
	    capabilities: llm.ModelCapabilities;
	    default_context_window: number;
	    default_output_limit: number;
	    default_tokenizer_type: string;
	    default_family: string;
	    default_protocol: string;
	    default_capabilities: llm.ModelCapabilities;
	    has_override: boolean;
	    has_protocol_override?: boolean;
	
	    static createFrom(source: any = {}) {
	        return new ModelConfigResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.model = source["model"];
	        this.context_window = source["context_window"];
	        this.output_limit = source["output_limit"];
	        this.tokenizer_type = source["tokenizer_type"];
	        this.family = source["family"];
	        this.protocol = source["protocol"];
	        this.capabilities = this.convertValues(source["capabilities"], llm.ModelCapabilities);
	        this.default_context_window = source["default_context_window"];
	        this.default_output_limit = source["default_output_limit"];
	        this.default_tokenizer_type = source["default_tokenizer_type"];
	        this.default_family = source["default_family"];
	        this.default_protocol = source["default_protocol"];
	        this.default_capabilities = this.convertValues(source["default_capabilities"], llm.ModelCapabilities);
	        this.has_override = source["has_override"];
	        this.has_protocol_override = source["has_protocol_override"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class ModelMetadataInfo {
	    context_window: number;
	    output_limit: number;
	    protocol?: string;
	    capabilities?: llm.ModelCapabilities;
	
	    static createFrom(source: any = {}) {
	        return new ModelMetadataInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.context_window = source["context_window"];
	        this.output_limit = source["output_limit"];
	        this.protocol = source["protocol"];
	        this.capabilities = this.convertValues(source["capabilities"], llm.ModelCapabilities);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ModelProfilesCompactionResp {
	    keep_last: number;
	    block_size: number;
	    trigger_percent: number;
	
	    static createFrom(source: any = {}) {
	        return new ModelProfilesCompactionResp(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.keep_last = source["keep_last"];
	        this.block_size = source["block_size"];
	        this.trigger_percent = source["trigger_percent"];
	    }
	}
	export class ModelProfilesContextResp {
	    enabled: boolean;
	    compaction: ModelProfilesCompactionResp;
	    tool_output_keep_last_n: number;
	    output_token_reserve: number;
	
	    static createFrom(source: any = {}) {
	        return new ModelProfilesContextResp(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.enabled = source["enabled"];
	        this.compaction = this.convertValues(source["compaction"], ModelProfilesCompactionResp);
	        this.tool_output_keep_last_n = source["tool_output_keep_last_n"];
	        this.output_token_reserve = source["output_token_reserve"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ModelProfilesLoopHardeningResp {
	    enabled: boolean;
	    repeat_nudge_threshold: number;
	    parse_error_abort_threshold: number;
	    fruitless_nudge_threshold: number;
	    fruitless_abort_threshold: number;
	    same_tool_repeat_nudge_threshold: number;
	
	    static createFrom(source: any = {}) {
	        return new ModelProfilesLoopHardeningResp(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.enabled = source["enabled"];
	        this.repeat_nudge_threshold = source["repeat_nudge_threshold"];
	        this.parse_error_abort_threshold = source["parse_error_abort_threshold"];
	        this.fruitless_nudge_threshold = source["fruitless_nudge_threshold"];
	        this.fruitless_abort_threshold = source["fruitless_abort_threshold"];
	        this.same_tool_repeat_nudge_threshold = source["same_tool_repeat_nudge_threshold"];
	    }
	}
	export class ModelProfilesSamplingResp {
	    enabled: boolean;
	    temperature: number;
	    top_p: number;
	    top_k: number;
	    repetition_penalty: number;
	    presence_penalty: number;
	    reasoning_effort: string;
	
	    static createFrom(source: any = {}) {
	        return new ModelProfilesSamplingResp(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.enabled = source["enabled"];
	        this.temperature = source["temperature"];
	        this.top_p = source["top_p"];
	        this.top_k = source["top_k"];
	        this.repetition_penalty = source["repetition_penalty"];
	        this.presence_penalty = source["presence_penalty"];
	        this.reasoning_effort = source["reasoning_effort"];
	    }
	}
	export class ModelProfilesSystemPromptResp {
	    lite: boolean;
	    few_shot: boolean;
	    reasoning_scaffold: boolean;
	
	    static createFrom(source: any = {}) {
	        return new ModelProfilesSystemPromptResp(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.lite = source["lite"];
	        this.few_shot = source["few_shot"];
	        this.reasoning_scaffold = source["reasoning_scaffold"];
	    }
	}
	export class ModelProfilesEssentialToolsValues {
	    enabled: boolean;
	    always_present: string[];
	    compact_descriptions: boolean;
	    wait_tools: boolean;
	
	    static createFrom(source: any = {}) {
	        return new ModelProfilesEssentialToolsValues(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.enabled = source["enabled"];
	        this.always_present = source["always_present"];
	        this.compact_descriptions = source["compact_descriptions"];
	        this.wait_tools = source["wait_tools"];
	    }
	}
	export class ModelProfileValues {
	    essential_tools: ModelProfilesEssentialToolsValues;
	    system_prompt: ModelProfilesSystemPromptResp;
	    sampling: ModelProfilesSamplingResp;
	    loop_hardening: ModelProfilesLoopHardeningResp;
	    context: ModelProfilesContextResp;
	
	    static createFrom(source: any = {}) {
	        return new ModelProfileValues(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.essential_tools = this.convertValues(source["essential_tools"], ModelProfilesEssentialToolsValues);
	        this.system_prompt = this.convertValues(source["system_prompt"], ModelProfilesSystemPromptResp);
	        this.sampling = this.convertValues(source["sampling"], ModelProfilesSamplingResp);
	        this.loop_hardening = this.convertValues(source["loop_hardening"], ModelProfilesLoopHardeningResp);
	        this.context = this.convertValues(source["context"], ModelProfilesContextResp);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ModelProfileDTO {
	    id: string;
	    name: string;
	    kind: string;
	    values: ModelProfileValues;
	
	    static createFrom(source: any = {}) {
	        return new ModelProfileDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.name = source["name"];
	        this.kind = source["kind"];
	        this.values = this.convertValues(source["values"], ModelProfileValues);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ModelProfileUpdateRequest {
	    name?: string;
	    config?: ModelProfileValues;
	
	    static createFrom(source: any = {}) {
	        return new ModelProfileUpdateRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.config = this.convertValues(source["config"], ModelProfileValues);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class ModelProfilesBuiltinTool {
	    name: string;
	    description: string;
	
	    static createFrom(source: any = {}) {
	        return new ModelProfilesBuiltinTool(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.description = source["description"];
	    }
	}
	
	
	
	
	export class ModelProfilesToolGroup {
	    id: string;
	    title: string;
	    description: string;
	    tools: string[];
	
	    static createFrom(source: any = {}) {
	        return new ModelProfilesToolGroup(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.title = source["title"];
	        this.description = source["description"];
	        this.tools = source["tools"];
	    }
	}
	export class ModelProfilesResponse {
	    enabled: boolean;
	    profiles: ModelProfileDTO[];
	    active_id: string;
	    suggested_profile_id?: string;
	    builtin_tools: ModelProfilesBuiltinTool[];
	    tool_groups: ModelProfilesToolGroup[];
	    protected_tools: string[];
	    warnings: string[];
	
	    static createFrom(source: any = {}) {
	        return new ModelProfilesResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.enabled = source["enabled"];
	        this.profiles = this.convertValues(source["profiles"], ModelProfileDTO);
	        this.active_id = source["active_id"];
	        this.suggested_profile_id = source["suggested_profile_id"];
	        this.builtin_tools = this.convertValues(source["builtin_tools"], ModelProfilesBuiltinTool);
	        this.tool_groups = this.convertValues(source["tool_groups"], ModelProfilesToolGroup);
	        this.protected_tools = source["protected_tools"];
	        this.warnings = source["warnings"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	
	
	
	export class NewHypothesisCard {
	    title: string;
	    statement?: string;
	    verification_criterion?: string;
	    timebox?: string;
	    parents?: string[];
	
	    static createFrom(source: any = {}) {
	        return new NewHypothesisCard(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.title = source["title"];
	        this.statement = source["statement"];
	        this.verification_criterion = source["verification_criterion"];
	        this.timebox = source["timebox"];
	        this.parents = source["parents"];
	    }
	}
	export class OptimizePromptResponse {
	    optimized_prompt: string;
	    keywords: string[];
	    used_context: boolean;
	
	    static createFrom(source: any = {}) {
	        return new OptimizePromptResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.optimized_prompt = source["optimized_prompt"];
	        this.keywords = source["keywords"];
	        this.used_context = source["used_context"];
	    }
	}
	export class PaperResearchLinkDTO {
	    hypothesis_id: string;
	    research_id: string;
	
	    static createFrom(source: any = {}) {
	        return new PaperResearchLinkDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.hypothesis_id = source["hypothesis_id"];
	        this.research_id = source["research_id"];
	    }
	}
	export class PaperDTO {
	    id: string;
	    slug: string;
	    title: string;
	    authors: string[];
	    year: number;
	    venue: string;
	    identifiers: papers.Identifier[];
	    mode: string;
	    reading: string;
	    verdict: string;
	    confidence: string;
	    research_ids: string[];
	    anchors: papers.Anchor[];
	    claims: papers.Claim[];
	    red_flags: papers.RedFlag[];
	    uncertainties: papers.Uncertainty[];
	    dir: string;
	    card_path: string;
	    pinned: boolean;
	    linked_research: PaperResearchLinkDTO[];
	
	    static createFrom(source: any = {}) {
	        return new PaperDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.slug = source["slug"];
	        this.title = source["title"];
	        this.authors = source["authors"];
	        this.year = source["year"];
	        this.venue = source["venue"];
	        this.identifiers = this.convertValues(source["identifiers"], papers.Identifier);
	        this.mode = source["mode"];
	        this.reading = source["reading"];
	        this.verdict = source["verdict"];
	        this.confidence = source["confidence"];
	        this.research_ids = source["research_ids"];
	        this.anchors = this.convertValues(source["anchors"], papers.Anchor);
	        this.claims = this.convertValues(source["claims"], papers.Claim);
	        this.red_flags = this.convertValues(source["red_flags"], papers.RedFlag);
	        this.uncertainties = this.convertValues(source["uncertainties"], papers.Uncertainty);
	        this.dir = source["dir"];
	        this.card_path = source["card_path"];
	        this.pinned = source["pinned"];
	        this.linked_research = this.convertValues(source["linked_research"], PaperResearchLinkDTO);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class PaperLiteratureDTO {
	    status: string;
	    message: string;
	    path: string;
	    content: string;
	
	    static createFrom(source: any = {}) {
	        return new PaperLiteratureDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.status = source["status"];
	        this.message = source["message"];
	        this.path = source["path"];
	        this.content = source["content"];
	    }
	}
	export class PaperOriginalDTO {
	    status: string;
	    url: string;
	
	    static createFrom(source: any = {}) {
	        return new PaperOriginalDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.status = source["status"];
	        this.url = source["url"];
	    }
	}
	
	export class PapersDTO {
	    project_id: string;
	    research_root: string;
	    root: string;
	    papers: PaperDTO[];
	    pinned: string[];
	
	    static createFrom(source: any = {}) {
	        return new PapersDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.project_id = source["project_id"];
	        this.research_root = source["research_root"];
	        this.root = source["root"];
	        this.papers = this.convertValues(source["papers"], PaperDTO);
	        this.pinned = source["pinned"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class PathStat {
	    exists: boolean;
	    is_dir: boolean;
	
	    static createFrom(source: any = {}) {
	        return new PathStat(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.exists = source["exists"];
	        this.is_dir = source["is_dir"];
	    }
	}
	export class ProjectUIStateRequest {
	    project_id: string;
	    saved_session_id: string;
	    open_tabs: string[];
	    active_file: string;
	
	    static createFrom(source: any = {}) {
	        return new ProjectUIStateRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.project_id = source["project_id"];
	        this.saved_session_id = source["saved_session_id"];
	        this.open_tabs = source["open_tabs"];
	        this.active_file = source["active_file"];
	    }
	}
	export class ProjectUIStateResponse {
	    project_id: string;
	    saved_session_id: string;
	    open_tabs: string[];
	    active_file: string;
	    updated_at: string;
	
	    static createFrom(source: any = {}) {
	        return new ProjectUIStateResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.project_id = source["project_id"];
	        this.saved_session_id = source["saved_session_id"];
	        this.open_tabs = source["open_tabs"];
	        this.active_file = source["active_file"];
	        this.updated_at = source["updated_at"];
	    }
	}
	export class PromptSuggestionsResponse {
	    session_id: string;
	    project_id?: string;
	    source: string;
	    suggestions: core.PromptSuggestion[];
	
	    static createFrom(source: any = {}) {
	        return new PromptSuggestionsResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.session_id = source["session_id"];
	        this.project_id = source["project_id"];
	        this.source = source["source"];
	        this.suggestions = this.convertValues(source["suggestions"], core.PromptSuggestion);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	
	export class ProviderModelsResponse {
	    models: string[];
	    metadata: Record<string, ModelMetadataInfo>;
	
	    static createFrom(source: any = {}) {
	        return new ProviderModelsResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.models = source["models"];
	        this.metadata = this.convertValues(source["metadata"], ModelMetadataInfo, true);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ProxySettingsRequest {
	    enabled: boolean;
	    url: string;
	    bypass_list: string[];
	    tls_cert_dir: string;
	
	    static createFrom(source: any = {}) {
	        return new ProxySettingsRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.enabled = source["enabled"];
	        this.url = source["url"];
	        this.bypass_list = source["bypass_list"];
	        this.tls_cert_dir = source["tls_cert_dir"];
	    }
	}
	
	
	export class ResearchGraph {
	    nodes: research.HypothesisNode[];
	    edges: research.HypothesisEdge[];
	
	    static createFrom(source: any = {}) {
	        return new ResearchGraph(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.nodes = this.convertValues(source["nodes"], research.HypothesisNode);
	        this.edges = this.convertValues(source["edges"], research.HypothesisEdge);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ResearchMetrics {
	    total: number;
	    by_status: Record<string, number>;
	    confirmation_rate: number;
	    depth: number;
	    breadth: number;
	    active_front?: string[];
	
	    static createFrom(source: any = {}) {
	        return new ResearchMetrics(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.total = source["total"];
	        this.by_status = source["by_status"];
	        this.confirmation_rate = source["confirmation_rate"];
	        this.depth = source["depth"];
	        this.breadth = source["breadth"];
	        this.active_front = source["active_front"];
	    }
	}
	export class ResearchGraphDTO {
	    project_id: string;
	    graph: ResearchGraph;
	    metrics: ResearchMetrics;
	    has_report: boolean;
	    log: research.ResearchLogEntry[];
	
	    static createFrom(source: any = {}) {
	        return new ResearchGraphDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.project_id = source["project_id"];
	        this.graph = this.convertValues(source["graph"], ResearchGraph);
	        this.metrics = this.convertValues(source["metrics"], ResearchMetrics);
	        this.has_report = source["has_report"];
	        this.log = this.convertValues(source["log"], research.ResearchLogEntry);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class ResearchNextStepDTO {
	    project_id: string;
	    action: string;
	    target?: string;
	    reason: string;
	    skill: string;
	
	    static createFrom(source: any = {}) {
	        return new ResearchNextStepDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.project_id = source["project_id"];
	        this.action = source["action"];
	        this.target = source["target"];
	        this.reason = source["reason"];
	        this.skill = source["skill"];
	    }
	}
	export class ResearchStatusDTO {
	    enabled: boolean;
	    project_id: string;
	    research_root: string;
	    root?: research.ResearchRoot;
	    pinned_research: string[];
	    pinned_hypotheses: Record<string, Array<string>>;
	    legacy_research_roots: string[];
	
	    static createFrom(source: any = {}) {
	        return new ResearchStatusDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.enabled = source["enabled"];
	        this.project_id = source["project_id"];
	        this.research_root = source["research_root"];
	        this.root = this.convertValues(source["root"], research.ResearchRoot);
	        this.pinned_research = source["pinned_research"];
	        this.pinned_hypotheses = source["pinned_hypotheses"];
	        this.legacy_research_roots = source["legacy_research_roots"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class SDDActionDTO {
	    kind: string;
	    label: string;
	    skill?: string;
	    prompt?: string;
	    concept?: string;
	    requires: string[];
	    available: boolean;
	    skill_available: boolean;
	    unavailable_at: string[];
	
	    static createFrom(source: any = {}) {
	        return new SDDActionDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.kind = source["kind"];
	        this.label = source["label"];
	        this.skill = source["skill"];
	        this.prompt = source["prompt"];
	        this.concept = source["concept"];
	        this.requires = source["requires"];
	        this.available = source["available"];
	        this.skill_available = source["skill_available"];
	        this.unavailable_at = source["unavailable_at"];
	    }
	}
	export class SDDCountsDTO {
	    documents: number;
	    findings: number;
	    by_concept: Record<string, number>;
	    findings_by_kind: Record<string, number>;
	
	    static createFrom(source: any = {}) {
	        return new SDDCountsDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.documents = source["documents"];
	        this.findings = source["findings"];
	        this.by_concept = source["by_concept"];
	        this.findings_by_kind = source["findings_by_kind"];
	    }
	}
	export class SDDIndexTaskDTO {
	    task: string;
	    specs: string[];
	
	    static createFrom(source: any = {}) {
	        return new SDDIndexTaskDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.task = source["task"];
	        this.specs = source["specs"];
	    }
	}
	export class SDDTaskItemDTO {
	    text: string;
	    done: boolean;
	
	    static createFrom(source: any = {}) {
	        return new SDDTaskItemDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.text = source["text"];
	        this.done = source["done"];
	    }
	}
	export class SDDDocumentDTO {
	    path: string;
	    root: string;
	    concept: string;
	    label?: string;
	    section?: string;
	    name: string;
	    number?: string;
	    slug: string;
	    title?: string;
	    display_title?: string;
	    date?: string;
	    headings: string[];
	    key_files: string[];
	    cross_refs: string[];
	    frontmatter?: Record<string, string>;
	    status?: string;
	    superseded_by?: string;
	    purpose?: string;
	    requirements: string[];
	    scenarios: string[];
	    deltas: string[];
	    principles: string[];
	    user_stories: string[];
	    task_items: SDDTaskItemDTO[];
	    tasks: SDDIndexTaskDTO[];
	    missing: string[];
	
	    static createFrom(source: any = {}) {
	        return new SDDDocumentDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.path = source["path"];
	        this.root = source["root"];
	        this.concept = source["concept"];
	        this.label = source["label"];
	        this.section = source["section"];
	        this.name = source["name"];
	        this.number = source["number"];
	        this.slug = source["slug"];
	        this.title = source["title"];
	        this.display_title = source["display_title"];
	        this.date = source["date"];
	        this.headings = source["headings"];
	        this.key_files = source["key_files"];
	        this.cross_refs = source["cross_refs"];
	        this.frontmatter = source["frontmatter"];
	        this.status = source["status"];
	        this.superseded_by = source["superseded_by"];
	        this.purpose = source["purpose"];
	        this.requirements = source["requirements"];
	        this.scenarios = source["scenarios"];
	        this.deltas = source["deltas"];
	        this.principles = source["principles"];
	        this.user_stories = source["user_stories"];
	        this.task_items = this.convertValues(source["task_items"], SDDTaskItemDTO);
	        this.tasks = this.convertValues(source["tasks"], SDDIndexTaskDTO);
	        this.missing = source["missing"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class SDDFindingDTO {
	    kind: string;
	    file: string;
	    detail: string;
	    message?: string;
	    severity: string;
	
	    static createFrom(source: any = {}) {
	        return new SDDFindingDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.kind = source["kind"];
	        this.file = source["file"];
	        this.detail = source["detail"];
	        this.message = source["message"];
	        this.severity = source["severity"];
	    }
	}
	export class SDDMatchedSkillDTO {
	    name: string;
	    dir: string;
	    scope: string;
	
	    static createFrom(source: any = {}) {
	        return new SDDMatchedSkillDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.dir = source["dir"];
	        this.scope = source["scope"];
	    }
	}
	export class SDDFrameworkDTO {
	    id: string;
	    label: string;
	    description?: string;
	    docs_url?: string;
	    origin: string;
	    scope: string;
	    tree_present: boolean;
	    root_present: boolean;
	    marker_present: boolean;
	    skills: SDDMatchedSkillDTO[];
	
	    static createFrom(source: any = {}) {
	        return new SDDFrameworkDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.label = source["label"];
	        this.description = source["description"];
	        this.docs_url = source["docs_url"];
	        this.origin = source["origin"];
	        this.scope = source["scope"];
	        this.tree_present = source["tree_present"];
	        this.root_present = source["root_present"];
	        this.marker_present = source["marker_present"];
	        this.skills = this.convertValues(source["skills"], SDDMatchedSkillDTO);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	
	export class SDDNodeDTO {
	    id: string;
	    kind: string;
	    path: string;
	    label: string;
	    concept?: string;
	    name: string;
	    parent?: string;
	    children: string[];
	    missing?: string[];
	
	    static createFrom(source: any = {}) {
	        return new SDDNodeDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.kind = source["kind"];
	        this.path = source["path"];
	        this.label = source["label"];
	        this.concept = source["concept"];
	        this.name = source["name"];
	        this.parent = source["parent"];
	        this.children = source["children"];
	        this.missing = source["missing"];
	    }
	}
	export class SDDRootDTO {
	    id: string;
	    path: string;
	    label?: string;
	    required: boolean;
	    present: boolean;
	
	    static createFrom(source: any = {}) {
	        return new SDDRootDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.path = source["path"];
	        this.label = source["label"];
	        this.required = source["required"];
	        this.present = source["present"];
	    }
	}
	
	export class SDDViewDTO {
	    id: string;
	    label: string;
	    kind: string;
	    nodes: string[];
	    paths?: string[];
	
	    static createFrom(source: any = {}) {
	        return new SDDViewDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.label = source["label"];
	        this.kind = source["kind"];
	        this.nodes = source["nodes"];
	        this.paths = source["paths"];
	    }
	}
	export class ScheduledTaskAttachmentDTO {
	    id: string;
	    original_name: string;
	    format: string;
	    is_image: boolean;
	    size_bytes: number;
	    thumbnail?: string;
	
	    static createFrom(source: any = {}) {
	        return new ScheduledTaskAttachmentDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.original_name = source["original_name"];
	        this.format = source["format"];
	        this.is_image = source["is_image"];
	        this.size_bytes = source["size_bytes"];
	        this.thumbnail = source["thumbnail"];
	    }
	}
	export class ScheduledTaskWorkDirDTO {
	    path: string;
	    description?: string;
	
	    static createFrom(source: any = {}) {
	        return new ScheduledTaskWorkDirDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.path = source["path"];
	        this.description = source["description"];
	    }
	}
	export class ScheduledTaskWorkspaceDTO {
	    branch: string;
	    create_branch: boolean;
	    start_point: string;
	
	    static createFrom(source: any = {}) {
	        return new ScheduledTaskWorkspaceDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.branch = source["branch"];
	        this.create_branch = source["create_branch"];
	        this.start_point = source["start_point"];
	    }
	}
	export class ScheduledTaskParamsDTO {
	    active_skills: string[];
	    active_agents: string[];
	    active_mcp_servers: string[];
	    model_override: string;
	    reasoning_effort: string;
	    workspace?: ScheduledTaskWorkspaceDTO;
	    workdirs: ScheduledTaskWorkDirDTO[];
	    attachments: ScheduledTaskAttachmentDTO[];
	
	    static createFrom(source: any = {}) {
	        return new ScheduledTaskParamsDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.active_skills = source["active_skills"];
	        this.active_agents = source["active_agents"];
	        this.active_mcp_servers = source["active_mcp_servers"];
	        this.model_override = source["model_override"];
	        this.reasoning_effort = source["reasoning_effort"];
	        this.workspace = this.convertValues(source["workspace"], ScheduledTaskWorkspaceDTO);
	        this.workdirs = this.convertValues(source["workdirs"], ScheduledTaskWorkDirDTO);
	        this.attachments = this.convertValues(source["attachments"], ScheduledTaskAttachmentDTO);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ScheduledTaskRunDTO {
	    id: string;
	    task_id: string;
	    session_id: string;
	    // Go type: time
	    started_at: any;
	    status: string;
	    error?: string;
	
	    static createFrom(source: any = {}) {
	        return new ScheduledTaskRunDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.task_id = source["task_id"];
	        this.session_id = source["session_id"];
	        this.started_at = this.convertValues(source["started_at"], null);
	        this.status = source["status"];
	        this.error = source["error"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ScheduledTaskRunSummaryDTO {
	    total: number;
	    dispatched: number;
	    failed: number;
	    skipped: number;
	    last?: ScheduledTaskRunDTO;
	
	    static createFrom(source: any = {}) {
	        return new ScheduledTaskRunSummaryDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.total = source["total"];
	        this.dispatched = source["dispatched"];
	        this.failed = source["failed"];
	        this.skipped = source["skipped"];
	        this.last = this.convertValues(source["last"], ScheduledTaskRunDTO);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ScheduledTaskRecurrenceDTO {
	    kind: string;
	    interval?: number;
	    time?: string;
	    weekdays?: number[];
	    day_of_month?: number;
	
	    static createFrom(source: any = {}) {
	        return new ScheduledTaskRecurrenceDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.kind = source["kind"];
	        this.interval = source["interval"];
	        this.time = source["time"];
	        this.weekdays = source["weekdays"];
	        this.day_of_month = source["day_of_month"];
	    }
	}
	export class ScheduledTaskDTO {
	    id: string;
	    project_id: string;
	    name: string;
	    message_text: string;
	    // Go type: time
	    next_run_at?: any;
	    recurrence?: ScheduledTaskRecurrenceDTO;
	    single_session: boolean;
	    pinned: boolean;
	    // Go type: time
	    created_at: any;
	    // Go type: time
	    last_run_at?: any;
	    runs: ScheduledTaskRunSummaryDTO;
	    params: ScheduledTaskParamsDTO;
	
	    static createFrom(source: any = {}) {
	        return new ScheduledTaskDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.project_id = source["project_id"];
	        this.name = source["name"];
	        this.message_text = source["message_text"];
	        this.next_run_at = this.convertValues(source["next_run_at"], null);
	        this.recurrence = this.convertValues(source["recurrence"], ScheduledTaskRecurrenceDTO);
	        this.single_session = source["single_session"];
	        this.pinned = source["pinned"];
	        this.created_at = this.convertValues(source["created_at"], null);
	        this.last_run_at = this.convertValues(source["last_run_at"], null);
	        this.runs = this.convertValues(source["runs"], ScheduledTaskRunSummaryDTO);
	        this.params = this.convertValues(source["params"], ScheduledTaskParamsDTO);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ScheduledTaskInput {
	    project_id: string;
	    name: string;
	    message_text: string;
	    next_run_at: string;
	    recurrence?: ScheduledTaskRecurrenceDTO;
	    single_session: boolean;
	    active_skills: string[];
	    active_agents: string[];
	    active_mcp_servers: string[];
	    model_override: string;
	    reasoning_effort: string;
	    workspace?: ScheduledTaskWorkspaceDTO;
	    workdirs: ScheduledTaskWorkDirDTO[];
	    keep_attachment_ids?: string[];
	    origin_session_id?: string;
	    new_attachment_paths?: string[];
	
	    static createFrom(source: any = {}) {
	        return new ScheduledTaskInput(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.project_id = source["project_id"];
	        this.name = source["name"];
	        this.message_text = source["message_text"];
	        this.next_run_at = source["next_run_at"];
	        this.recurrence = this.convertValues(source["recurrence"], ScheduledTaskRecurrenceDTO);
	        this.single_session = source["single_session"];
	        this.active_skills = source["active_skills"];
	        this.active_agents = source["active_agents"];
	        this.active_mcp_servers = source["active_mcp_servers"];
	        this.model_override = source["model_override"];
	        this.reasoning_effort = source["reasoning_effort"];
	        this.workspace = this.convertValues(source["workspace"], ScheduledTaskWorkspaceDTO);
	        this.workdirs = this.convertValues(source["workdirs"], ScheduledTaskWorkDirDTO);
	        this.keep_attachment_ids = source["keep_attachment_ids"];
	        this.origin_session_id = source["origin_session_id"];
	        this.new_attachment_paths = source["new_attachment_paths"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	
	
	
	export class ScheduledTaskSaveResult {
	    task: ScheduledTaskDTO;
	    failed_attachments?: session.AttachmentFailure[];
	
	    static createFrom(source: any = {}) {
	        return new ScheduledTaskSaveResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.task = this.convertValues(source["task"], ScheduledTaskDTO);
	        this.failed_attachments = this.convertValues(source["failed_attachments"], session.AttachmentFailure);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	
	export class SearchRequest {
	    query: string;
	    top_k: number;
	    file_pattern: string;
	    must_match: string[];
	    mode: string;
	
	    static createFrom(source: any = {}) {
	        return new SearchRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.query = source["query"];
	        this.top_k = source["top_k"];
	        this.file_pattern = source["file_pattern"];
	        this.must_match = source["must_match"];
	        this.mode = source["mode"];
	    }
	}
	export class SearchSettingsRequest {
	    provider: string;
	    api_key: string;
	    base_url: string;
	
	    static createFrom(source: any = {}) {
	        return new SearchSettingsRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.provider = source["provider"];
	        this.api_key = source["api_key"];
	        this.base_url = source["base_url"];
	    }
	}
	export class SilentSubPolicyResponse {
	    mode: string;
	
	    static createFrom(source: any = {}) {
	        return new SilentSubPolicyResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.mode = source["mode"];
	    }
	}
	export class SilentModeResponse {
	    tool_confirm: SilentSubPolicyResponse;
	    user_confirm: SilentSubPolicyResponse;
	    step_limit: SilentSubPolicyResponse;
	    ask_user: SilentSubPolicyResponse;
	
	    static createFrom(source: any = {}) {
	        return new SilentModeResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.tool_confirm = this.convertValues(source["tool_confirm"], SilentSubPolicyResponse);
	        this.user_confirm = this.convertValues(source["user_confirm"], SilentSubPolicyResponse);
	        this.step_limit = this.convertValues(source["step_limit"], SilentSubPolicyResponse);
	        this.ask_user = this.convertValues(source["ask_user"], SilentSubPolicyResponse);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class SecuritySettingsResponse {
	    groups: Record<string, GroupPolicyResponse>;
	    auto_approve_workspace_writes: boolean;
	    autonomy_mode: string;
	    silent_mode: SilentModeResponse;
	    judge_available: boolean;
	
	    static createFrom(source: any = {}) {
	        return new SecuritySettingsResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.groups = this.convertValues(source["groups"], GroupPolicyResponse, true);
	        this.auto_approve_workspace_writes = source["auto_approve_workspace_writes"];
	        this.autonomy_mode = source["autonomy_mode"];
	        this.silent_mode = this.convertValues(source["silent_mode"], SilentModeResponse);
	        this.judge_available = source["judge_available"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class SessionArchiveInspect {
	    schema_version: number;
	    source_project_name: string;
	    session_name: string;
	    session_created_at: string;
	    session_last_active_at: string;
	    model: string;
	    family: string;
	    counts: Record<string, number>;
	    options: sessionexport.Options;
	    warnings?: string[];
	
	    static createFrom(source: any = {}) {
	        return new SessionArchiveInspect(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.schema_version = source["schema_version"];
	        this.source_project_name = source["source_project_name"];
	        this.session_name = source["session_name"];
	        this.session_created_at = source["session_created_at"];
	        this.session_last_active_at = source["session_last_active_at"];
	        this.model = source["model"];
	        this.family = source["family"];
	        this.counts = source["counts"];
	        this.options = this.convertValues(source["options"], sessionexport.Options);
	        this.warnings = source["warnings"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class SessionDeleteOptions {
	    confirm_uncommitted_loss: boolean;
	    unlock_locked_tree: boolean;
	
	    static createFrom(source: any = {}) {
	        return new SessionDeleteOptions(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.confirm_uncommitted_loss = source["confirm_uncommitted_loss"];
	        this.unlock_locked_tree = source["unlock_locked_tree"];
	    }
	}
	export class SessionImportResult {
	    session_id: string;
	    warnings?: string[];
	    renamed_files?: sessionexport.RenamedFile[];
	
	    static createFrom(source: any = {}) {
	        return new SessionImportResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.session_id = source["session_id"];
	        this.warnings = source["warnings"];
	        this.renamed_files = this.convertValues(source["renamed_files"], sessionexport.RenamedFile);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class SessionTokensResponse {
	    total_input_tokens: number;
	    total_output_tokens: number;
	    model: string;
	    family: string;
	    fill_percent: number;
	    used_tokens?: number;
	    max_tokens?: number;
	
	    static createFrom(source: any = {}) {
	        return new SessionTokensResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.total_input_tokens = source["total_input_tokens"];
	        this.total_output_tokens = source["total_output_tokens"];
	        this.model = source["model"];
	        this.family = source["family"];
	        this.fill_percent = source["fill_percent"];
	        this.used_tokens = source["used_tokens"];
	        this.max_tokens = source["max_tokens"];
	    }
	}
	export class SessionWorkspaceChoice {
	    branch: string;
	    create_branch: boolean;
	    start_point: string;
	
	    static createFrom(source: any = {}) {
	        return new SessionWorkspaceChoice(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.branch = source["branch"];
	        this.create_branch = source["create_branch"];
	        this.start_point = source["start_point"];
	    }
	}
	export class ShellExecToolSettings {
	    command: string[];
	    shell: string;
	
	    static createFrom(source: any = {}) {
	        return new ShellExecToolSettings(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.command = source["command"];
	        this.shell = source["shell"];
	    }
	}
	export class ShellExecSettingsResponse {
	    bash_exec: ShellExecToolSettings;
	    posh_exec: ShellExecToolSettings;
	
	    static createFrom(source: any = {}) {
	        return new ShellExecSettingsResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.bash_exec = this.convertValues(source["bash_exec"], ShellExecToolSettings);
	        this.posh_exec = this.convertValues(source["posh_exec"], ShellExecToolSettings);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	
	
	
	export class SkillDescriptorDTO {
	    name: string;
	    description: string;
	
	    static createFrom(source: any = {}) {
	        return new SkillDescriptorDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.description = source["description"];
	    }
	}
	export class SpecsStatusDTO {
	    present: boolean;
	    tree_present: boolean;
	    root: string;
	    workspace: string;
	    detected: SDDFrameworkDTO[];
	    selectable_ids: string[];
	    active_id?: string;
	    active?: SDDFrameworkDTO;
	    selector_needed: boolean;
	    roots: SDDRootDTO[];
	    documents: SDDDocumentDTO[];
	    nodes: SDDNodeDTO[];
	    views: SDDViewDTO[];
	    findings: SDDFindingDTO[];
	    actions: SDDActionDTO[];
	    counts: SDDCountsDTO;
	    warnings: string[];
	
	    static createFrom(source: any = {}) {
	        return new SpecsStatusDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.present = source["present"];
	        this.tree_present = source["tree_present"];
	        this.root = source["root"];
	        this.workspace = source["workspace"];
	        this.detected = this.convertValues(source["detected"], SDDFrameworkDTO);
	        this.selectable_ids = source["selectable_ids"];
	        this.active_id = source["active_id"];
	        this.active = this.convertValues(source["active"], SDDFrameworkDTO);
	        this.selector_needed = source["selector_needed"];
	        this.roots = this.convertValues(source["roots"], SDDRootDTO);
	        this.documents = this.convertValues(source["documents"], SDDDocumentDTO);
	        this.nodes = this.convertValues(source["nodes"], SDDNodeDTO);
	        this.views = this.convertValues(source["views"], SDDViewDTO);
	        this.findings = this.convertValues(source["findings"], SDDFindingDTO);
	        this.actions = this.convertValues(source["actions"], SDDActionDTO);
	        this.counts = this.convertValues(source["counts"], SDDCountsDTO);
	        this.warnings = source["warnings"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class SystemFontsResponse {
	    ui_family: string;
	    mono_family: string;
	
	    static createFrom(source: any = {}) {
	        return new SystemFontsResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.ui_family = source["ui_family"];
	        this.mono_family = source["mono_family"];
	    }
	}
	export class TLSCertificateResponse {
	    fingerprint: string;
	
	    static createFrom(source: any = {}) {
	        return new TLSCertificateResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.fingerprint = source["fingerprint"];
	    }
	}
	export class ThemeDTO {
	    id: string;
	    name: string;
	    type: string;
	    css: string;
	
	    static createFrom(source: any = {}) {
	        return new ThemeDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.name = source["name"];
	        this.type = source["type"];
	        this.css = source["css"];
	    }
	}
	export class ThemeImportResult {
	    file: string;
	    theme?: ThemeDTO;
	    error?: string;
	
	    static createFrom(source: any = {}) {
	        return new ThemeImportResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.file = source["file"];
	        this.theme = this.convertValues(source["theme"], ThemeDTO);
	        this.error = source["error"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ToolInfo {
	    name: string;
	    description: string;
	    source: string;
	    group: string;
	    policy: string;
	
	    static createFrom(source: any = {}) {
	        return new ToolInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.description = source["description"];
	        this.source = source["source"];
	        this.group = source["group"];
	        this.policy = source["policy"];
	    }
	}
	export class ToolInstallPendingToolDTO {
	    name: string;
	    version: string;
	
	    static createFrom(source: any = {}) {
	        return new ToolInstallPendingToolDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.version = source["version"];
	    }
	}
	export class ToolInstallStatusDTO {
	    active: boolean;
	    pending: ToolInstallPendingToolDTO[];
	    tools_total: number;
	
	    static createFrom(source: any = {}) {
	        return new ToolInstallStatusDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.active = source["active"];
	        this.pending = this.convertValues(source["pending"], ToolInstallPendingToolDTO);
	        this.tools_total = source["tools_total"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class TrayCrashGuardNotice {
	    id: string;
	    message: string;
	    error_code: string;
	
	    static createFrom(source: any = {}) {
	        return new TrayCrashGuardNotice(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.message = source["message"];
	        this.error_code = source["error_code"];
	    }
	}
	export class TraySettings {
	    minimize_to_tray: boolean;
	
	    static createFrom(source: any = {}) {
	        return new TraySettings(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.minimize_to_tray = source["minimize_to_tray"];
	    }
	}
	export class UpdateInfo {
	    available: boolean;
	    current_version: string;
	    latest_version: string;
	    release_notes: string;
	    published_at: string;
	    html_url: string;
	    asset_name: string;
	
	    static createFrom(source: any = {}) {
	        return new UpdateInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.available = source["available"];
	        this.current_version = source["current_version"];
	        this.latest_version = source["latest_version"];
	        this.release_notes = source["release_notes"];
	        this.published_at = source["published_at"];
	        this.html_url = source["html_url"];
	        this.asset_name = source["asset_name"];
	    }
	}
	export class UpdateSettings {
	    auto_check: boolean;
	    skipped_version: string;
	    current_version: string;
	    operator_enabled: boolean;
	
	    static createFrom(source: any = {}) {
	        return new UpdateSettings(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.auto_check = source["auto_check"];
	        this.skipped_version = source["skipped_version"];
	        this.current_version = source["current_version"];
	        this.operator_enabled = source["operator_enabled"];
	    }
	}
	export class VectorGPUListResponse {
	    devices: GPUDeviceResponse[];
	    supported_providers: string[];
	
	    static createFrom(source: any = {}) {
	        return new VectorGPUListResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.devices = this.convertValues(source["devices"], GPUDeviceResponse);
	        this.supported_providers = source["supported_providers"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class VectorIndexDiagnosticsDump {
	    path: string;
	    bytes: number;
	    truncated: boolean;
	
	    static createFrom(source: any = {}) {
	        return new VectorIndexDiagnosticsDump(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.path = source["path"];
	        this.bytes = source["bytes"];
	        this.truncated = source["truncated"];
	    }
	}
	
	export class VectorIndexStatus {
	    focus_generation?: number;
	    state: string;
	    progress: number;
	    files_indexed: number;
	    total_files: number;
	    current_file: string;
	    branch: string;
	    phase: string;
	    indices: string[];
	    legs?: vectorindex.SearchLegHealth;
	    execution_provider?: string;
	    requested_execution_provider?: string;
	    cuda_verified?: boolean;
	    ov_device?: string;
	    provider_fallback_reason?: string;
	    store?: vectorindex.StoreLedger;
	    last_error?: string;
	    error_kind?: string;
	    stalled?: boolean;
	    stalled_stage?: string;
	    stalled_seconds?: number;
	    device_id?: number;
	
	    static createFrom(source: any = {}) {
	        return new VectorIndexStatus(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.focus_generation = source["focus_generation"];
	        this.state = source["state"];
	        this.progress = source["progress"];
	        this.files_indexed = source["files_indexed"];
	        this.total_files = source["total_files"];
	        this.current_file = source["current_file"];
	        this.branch = source["branch"];
	        this.phase = source["phase"];
	        this.indices = source["indices"];
	        this.legs = this.convertValues(source["legs"], vectorindex.SearchLegHealth);
	        this.execution_provider = source["execution_provider"];
	        this.requested_execution_provider = source["requested_execution_provider"];
	        this.cuda_verified = source["cuda_verified"];
	        this.ov_device = source["ov_device"];
	        this.provider_fallback_reason = source["provider_fallback_reason"];
	        this.store = this.convertValues(source["store"], vectorindex.StoreLedger);
	        this.last_error = source["last_error"];
	        this.error_kind = source["error_kind"];
	        this.stalled = source["stalled"];
	        this.stalled_stage = source["stalled_stage"];
	        this.stalled_seconds = source["stalled_seconds"];
	        this.device_id = source["device_id"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class VectorStoreEntry {
	    file_path: string;
	    file_name: string;
	    content: string;
	    score: number;
	    start_line: number;
	    end_line: number;
	    language: string;
	    vector_score?: number;
	    lexical_score?: number;
	    vector_rank?: number;
	    lexical_rank?: number;
	
	    static createFrom(source: any = {}) {
	        return new VectorStoreEntry(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.file_path = source["file_path"];
	        this.file_name = source["file_name"];
	        this.content = source["content"];
	        this.score = source["score"];
	        this.start_line = source["start_line"];
	        this.end_line = source["end_line"];
	        this.language = source["language"];
	        this.vector_score = source["vector_score"];
	        this.lexical_score = source["lexical_score"];
	        this.vector_rank = source["vector_rank"];
	        this.lexical_rank = source["lexical_rank"];
	    }
	}
	export class WebviewGpuAutoFallback {
	    policy: string;
	    reason: string;
	    detected_at: string;
	
	    static createFrom(source: any = {}) {
	        return new WebviewGpuAutoFallback(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.policy = source["policy"];
	        this.reason = source["reason"];
	        this.detected_at = source["detected_at"];
	    }
	}
	export class WebviewGpuPolicyInfo {
	    setting: string;
	    running: string;
	    running_source: string;
	    fallback?: WebviewGpuAutoFallback;
	    restart_required: boolean;
	    linux_only: boolean;
	    available: boolean;
	    binary_only: boolean;
	
	    static createFrom(source: any = {}) {
	        return new WebviewGpuPolicyInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.setting = source["setting"];
	        this.running = source["running"];
	        this.running_source = source["running_source"];
	        this.fallback = this.convertValues(source["fallback"], WebviewGpuAutoFallback);
	        this.restart_required = source["restart_required"];
	        this.linux_only = source["linux_only"];
	        this.available = source["available"];
	        this.binary_only = source["binary_only"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}

}

export namespace core {
	
	export class AnswerCategoryAssignment {
	    category: string;
	    sections: string[];
	
	    static createFrom(source: any = {}) {
	        return new AnswerCategoryAssignment(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.category = source["category"];
	        this.sections = source["sections"];
	    }
	}
	export class CompactionAvailability {
	    strategy: string;
	    available: boolean;
	    reclaim_tokens: number;
	    exact: boolean;
	
	    static createFrom(source: any = {}) {
	        return new CompactionAvailability(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.strategy = source["strategy"];
	        this.available = source["available"];
	        this.reclaim_tokens = source["reclaim_tokens"];
	        this.exact = source["exact"];
	    }
	}
	export class PromptSuggestion {
	    id: string;
	    session_id: string;
	    task_id: string;
	    kind: string;
	    text: string;
	    status: string;
	    // Go type: time
	    created_at: any;
	
	    static createFrom(source: any = {}) {
	        return new PromptSuggestion(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.session_id = source["session_id"];
	        this.task_id = source["task_id"];
	        this.kind = source["kind"];
	        this.text = source["text"];
	        this.status = source["status"];
	        this.created_at = this.convertValues(source["created_at"], null);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}

}

export namespace desktop {
	
	export class PendingGoalSuggestion {
	    request_id: string;
	    reason: string;
	
	    static createFrom(source: any = {}) {
	        return new PendingGoalSuggestion(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.request_id = source["request_id"];
	        this.reason = source["reason"];
	    }
	}
	export class PendingGoalProposal {
	    request_id: string;
	    condition: string;
	    verify: string;
	    verification_mode?: string;
	
	    static createFrom(source: any = {}) {
	        return new PendingGoalProposal(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.request_id = source["request_id"];
	        this.condition = source["condition"];
	        this.verify = source["verify"];
	        this.verification_mode = source["verification_mode"];
	    }
	}
	export class PendingMCPInput {
	    request_id: string;
	    server: string;
	    message: string;
	    schema: string;
	
	    static createFrom(source: any = {}) {
	        return new PendingMCPInput(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.request_id = source["request_id"];
	        this.server = source["server"];
	        this.message = source["message"];
	        this.schema = source["schema"];
	    }
	}
	export class PendingAskUser {
	    request_id: string;
	    questions: tools.AskUserQuestion[];
	
	    static createFrom(source: any = {}) {
	        return new PendingAskUser(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.request_id = source["request_id"];
	        this.questions = this.convertValues(source["questions"], tools.AskUserQuestion);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class PendingPlanApproval {
	    request_id: string;
	    plan_path: string;
	    plan_content: string;
	
	    static createFrom(source: any = {}) {
	        return new PendingPlanApproval(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.request_id = source["request_id"];
	        this.plan_path = source["plan_path"];
	        this.plan_content = source["plan_content"];
	    }
	}
	export class PendingStepLimit {
	    request_id: string;
	    current_step: number;
	    max_steps: number;
	    reason?: string;
	
	    static createFrom(source: any = {}) {
	        return new PendingStepLimit(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.request_id = source["request_id"];
	        this.current_step = source["current_step"];
	        this.max_steps = source["max_steps"];
	        this.reason = source["reason"];
	    }
	}
	export class PendingToolConfirm {
	    confirm_id: string;
	    tool: string;
	    args: string;
	    reasoning?: string;
	    tool_call_id?: string;
	    disable_judge?: boolean;
	
	    static createFrom(source: any = {}) {
	        return new PendingToolConfirm(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.confirm_id = source["confirm_id"];
	        this.tool = source["tool"];
	        this.args = source["args"];
	        this.reasoning = source["reasoning"];
	        this.tool_call_id = source["tool_call_id"];
	        this.disable_judge = source["disable_judge"];
	    }
	}
	export class PendingActionsResponse {
	    tool_confirms: PendingToolConfirm[];
	    step_limits: PendingStepLimit[];
	    plan_approvals: PendingPlanApproval[];
	    ask_user: PendingAskUser[];
	    mcp_input: PendingMCPInput[];
	    goal_proposals: PendingGoalProposal[];
	    goal_suggestions: PendingGoalSuggestion[];
	
	    static createFrom(source: any = {}) {
	        return new PendingActionsResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.tool_confirms = this.convertValues(source["tool_confirms"], PendingToolConfirm);
	        this.step_limits = this.convertValues(source["step_limits"], PendingStepLimit);
	        this.plan_approvals = this.convertValues(source["plan_approvals"], PendingPlanApproval);
	        this.ask_user = this.convertValues(source["ask_user"], PendingAskUser);
	        this.mcp_input = this.convertValues(source["mcp_input"], PendingMCPInput);
	        this.goal_proposals = this.convertValues(source["goal_proposals"], PendingGoalProposal);
	        this.goal_suggestions = this.convertValues(source["goal_suggestions"], PendingGoalSuggestion);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	
	
	
	
	
	
	export class WebAccessInfo {
	    enabled: boolean;
	    running: boolean;
	    url: string;
	    port: number;
	    configured_port: number;
	    configured_bind: string;
	    bind_is_loopback: boolean;
	    allow_insecure_lan: boolean;
	    allow_insecure_lan_required: boolean;
	    token: string;
	    token_pinned: boolean;
	    tls_enabled: boolean;
	    tls_cert: string;
	    tls_key: string;
	    cert_status: string;
	    cert_detail: string;
	
	    static createFrom(source: any = {}) {
	        return new WebAccessInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.enabled = source["enabled"];
	        this.running = source["running"];
	        this.url = source["url"];
	        this.port = source["port"];
	        this.configured_port = source["configured_port"];
	        this.configured_bind = source["configured_bind"];
	        this.bind_is_loopback = source["bind_is_loopback"];
	        this.allow_insecure_lan = source["allow_insecure_lan"];
	        this.allow_insecure_lan_required = source["allow_insecure_lan_required"];
	        this.token = source["token"];
	        this.token_pinned = source["token_pinned"];
	        this.tls_enabled = source["tls_enabled"];
	        this.tls_cert = source["tls_cert"];
	        this.tls_key = source["tls_key"];
	        this.cert_status = source["cert_status"];
	        this.cert_detail = source["cert_detail"];
	    }
	}
	export class wailsLogAdapter {
	
	
	    static createFrom(source: any = {}) {
	        return new wailsLogAdapter(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	
	    }
	}
	export class webviewGpuWatchdog {
	
	
	    static createFrom(source: any = {}) {
	        return new webviewGpuWatchdog(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	
	    }
	}

}

export namespace llm {
	
	export class ModelCapabilities {
	    attachment: boolean;
	    reasoning: boolean;
	    temperature: boolean;
	    tool_call: boolean;
	
	    static createFrom(source: any = {}) {
	        return new ModelCapabilities(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.attachment = source["attachment"];
	        this.reasoning = source["reasoning"];
	        this.temperature = source["temperature"];
	        this.tool_call = source["tool_call"];
	    }
	}

}

export namespace papers {
	
	export class Anchor {
	    label?: string;
	    ref?: string;
	    note?: string;
	
	    static createFrom(source: any = {}) {
	        return new Anchor(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.label = source["label"];
	        this.ref = source["ref"];
	        this.note = source["note"];
	    }
	}
	export class Claim {
	    claim: string;
	    evidence?: string;
	    location?: string;
	    stance?: string;
	
	    static createFrom(source: any = {}) {
	        return new Claim(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.claim = source["claim"];
	        this.evidence = source["evidence"];
	        this.location = source["location"];
	        this.stance = source["stance"];
	    }
	}
	export class Identifier {
	    scheme: string;
	    value: string;
	
	    static createFrom(source: any = {}) {
	        return new Identifier(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.scheme = source["scheme"];
	        this.value = source["value"];
	    }
	}
	export class RedFlag {
	    flag: string;
	    detail?: string;
	    severity?: string;
	
	    static createFrom(source: any = {}) {
	        return new RedFlag(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.flag = source["flag"];
	        this.detail = source["detail"];
	        this.severity = source["severity"];
	    }
	}
	export class Uncertainty {
	    item: string;
	    detail?: string;
	
	    static createFrom(source: any = {}) {
	        return new Uncertainty(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.item = source["item"];
	        this.detail = source["detail"];
	    }
	}

}

export namespace project {
	
	export class ResearchPins {
	    research: string[];
	    hypotheses: Record<string, Array<string>>;
	    papers?: string[];
	
	    static createFrom(source: any = {}) {
	        return new ResearchPins(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.research = source["research"];
	        this.hypotheses = source["hypotheses"];
	        this.papers = source["papers"];
	    }
	}
	export class ProjectInfo {
	    id: string;
	    name: string;
	    workspace_path: string;
	    is_external: boolean;
	    is_no_project: boolean;
	    archived: boolean;
	    research_pins: ResearchPins;
	    created_at: string;
	    last_active_at: string;
	
	    static createFrom(source: any = {}) {
	        return new ProjectInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.name = source["name"];
	        this.workspace_path = source["workspace_path"];
	        this.is_external = source["is_external"];
	        this.is_no_project = source["is_no_project"];
	        this.archived = source["archived"];
	        this.research_pins = this.convertValues(source["research_pins"], ResearchPins);
	        this.created_at = source["created_at"];
	        this.last_active_at = source["last_active_at"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class WorkDirectoryRecord {
	    id: string;
	    path: string;
	    description: string;
	    created_at: string;
	
	    static createFrom(source: any = {}) {
	        return new WorkDirectoryRecord(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.path = source["path"];
	        this.description = source["description"];
	        this.created_at = source["created_at"];
	    }
	}

}

export namespace research {
	
	export class Brief {
	    id: string;
	    title: string;
	    status?: string;
	    problem_domain?: string;
	    quarter?: string;
	    researchers?: string;
	    related_researches?: string;
	    research_question?: string;
	    success_criteria?: string;
	
	    static createFrom(source: any = {}) {
	        return new Brief(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.title = source["title"];
	        this.status = source["status"];
	        this.problem_domain = source["problem_domain"];
	        this.quarter = source["quarter"];
	        this.researchers = source["researchers"];
	        this.related_researches = source["related_researches"];
	        this.research_question = source["research_question"];
	        this.success_criteria = source["success_criteria"];
	    }
	}
	export class HypothesisEdge {
	    from: string;
	    to: string;
	
	    static createFrom(source: any = {}) {
	        return new HypothesisEdge(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.from = source["from"];
	        this.to = source["to"];
	    }
	}
	export class HypothesisNode {
	    id: string;
	    title: string;
	    status: string;
	    parents?: string[];
	    timebox?: string;
	    completed?: string;
	    result?: string;
	    statement?: string;
	    verification_criterion?: string;
	    experiment_notes?: string;
	    decision?: string;
	
	    static createFrom(source: any = {}) {
	        return new HypothesisNode(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.title = source["title"];
	        this.status = source["status"];
	        this.parents = source["parents"];
	        this.timebox = source["timebox"];
	        this.completed = source["completed"];
	        this.result = source["result"];
	        this.statement = source["statement"];
	        this.verification_criterion = source["verification_criterion"];
	        this.experiment_notes = source["experiment_notes"];
	        this.decision = source["decision"];
	    }
	}
	export class HypothesisGraph {
	    nodes: HypothesisNode[];
	    edges: HypothesisEdge[];
	
	    static createFrom(source: any = {}) {
	        return new HypothesisGraph(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.nodes = this.convertValues(source["nodes"], HypothesisNode);
	        this.edges = this.convertValues(source["edges"], HypothesisEdge);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class IndexEntry {
	    id: string;
	    title?: string;
	    path?: string;
	
	    static createFrom(source: any = {}) {
	        return new IndexEntry(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.title = source["title"];
	        this.path = source["path"];
	    }
	}
	export class Metrics {
	    total: number;
	    by_status: Record<string, number>;
	    confirmation_rate: number;
	    depth: number;
	    breadth: number;
	    active_front?: string[];
	
	    static createFrom(source: any = {}) {
	        return new Metrics(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.total = source["total"];
	        this.by_status = source["by_status"];
	        this.confirmation_rate = source["confirmation_rate"];
	        this.depth = source["depth"];
	        this.breadth = source["breadth"];
	        this.active_front = source["active_front"];
	    }
	}
	export class ResearchLogEntry {
	    id: string;
	    kind: string;
	    hypothesis_id?: string;
	    message: string;
	    created_at: string;
	
	    static createFrom(source: any = {}) {
	        return new ResearchLogEntry(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.kind = source["kind"];
	        this.hypothesis_id = source["hypothesis_id"];
	        this.message = source["message"];
	        this.created_at = source["created_at"];
	    }
	}
	export class ResearchProject {
	    id: string;
	    dir?: string;
	    brief: Brief;
	    graph: HypothesisGraph;
	    metrics: Metrics;
	    prior_art_count: number;
	    has_report: boolean;
	    log: ResearchLogEntry[];
	
	    static createFrom(source: any = {}) {
	        return new ResearchProject(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.dir = source["dir"];
	        this.brief = this.convertValues(source["brief"], Brief);
	        this.graph = this.convertValues(source["graph"], HypothesisGraph);
	        this.metrics = this.convertValues(source["metrics"], Metrics);
	        this.prior_art_count = source["prior_art_count"];
	        this.has_report = source["has_report"];
	        this.log = this.convertValues(source["log"], ResearchLogEntry);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ResearchRoot {
	    path: string;
	    index: IndexEntry[];
	    projects: ResearchProject[];
	    active_project_id?: string;
	
	    static createFrom(source: any = {}) {
	        return new ResearchRoot(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.path = source["path"];
	        this.index = this.convertValues(source["index"], IndexEntry);
	        this.projects = this.convertValues(source["projects"], ResearchProject);
	        this.active_project_id = source["active_project_id"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}

}

export namespace review {
	
	export class FileComment {
	    id: string;
	    session_id: string;
	    file_path: string;
	    body: string;
	    created_at: string;
	
	    static createFrom(source: any = {}) {
	        return new FileComment(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.session_id = source["session_id"];
	        this.file_path = source["file_path"];
	        this.body = source["body"];
	        this.created_at = source["created_at"];
	    }
	}
	export class HunkComment {
	    id: string;
	    session_id: string;
	    file_path: string;
	    hunk_id: string;
	    body: string;
	    created_at: string;
	
	    static createFrom(source: any = {}) {
	        return new HunkComment(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.session_id = source["session_id"];
	        this.file_path = source["file_path"];
	        this.hunk_id = source["hunk_id"];
	        this.body = source["body"];
	        this.created_at = source["created_at"];
	    }
	}
	export class Review {
	    session_id: string;
	    status: string;
	    general_comment: string;
	    hunk_comments: HunkComment[];
	    file_comments: FileComment[];
	    updated_at: string;
	
	    static createFrom(source: any = {}) {
	        return new Review(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.session_id = source["session_id"];
	        this.status = source["status"];
	        this.general_comment = source["general_comment"];
	        this.hunk_comments = this.convertValues(source["hunk_comments"], HunkComment);
	        this.file_comments = this.convertValues(source["file_comments"], FileComment);
	        this.updated_at = source["updated_at"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}

}

export namespace session {
	
	export class AnswerPresentationRecord {
	    answer_id: string;
	    category: string;
	    status: string;
	    html: string;
	    language: string;
	    input_tokens: number;
	    output_tokens: number;
	    secondary_categories: core.AnswerCategoryAssignment[];
	    session_id: string;
	    // Go type: time
	    created_at: any;
	
	    static createFrom(source: any = {}) {
	        return new AnswerPresentationRecord(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.answer_id = source["answer_id"];
	        this.category = source["category"];
	        this.status = source["status"];
	        this.html = source["html"];
	        this.language = source["language"];
	        this.input_tokens = source["input_tokens"];
	        this.output_tokens = source["output_tokens"];
	        this.secondary_categories = this.convertValues(source["secondary_categories"], core.AnswerCategoryAssignment);
	        this.session_id = source["session_id"];
	        this.created_at = this.convertValues(source["created_at"], null);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class AttachmentFailure {
	    path: string;
	    error: string;
	
	    static createFrom(source: any = {}) {
	        return new AttachmentFailure(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.path = source["path"];
	        this.error = source["error"];
	    }
	}
	export class AttachmentInfo {
	    id: string;
	    original_name: string;
	    format: string;
	    size_bytes: number;
	    is_image: boolean;
	    thumbnail?: string;
	    path?: string;
	    media_type?: string;
	
	    static createFrom(source: any = {}) {
	        return new AttachmentInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.original_name = source["original_name"];
	        this.format = source["format"];
	        this.size_bytes = source["size_bytes"];
	        this.is_image = source["is_image"];
	        this.thumbnail = source["thumbnail"];
	        this.path = source["path"];
	        this.media_type = source["media_type"];
	    }
	}
	export class ChatMessage {
	    id: number;
	    session_id: string;
	    role: string;
	    content: string;
	    reasoning_content?: string;
	    tool_calls?: number[];
	    metadata: number[];
	    answer_id?: string;
	    created_at: string;
	
	    static createFrom(source: any = {}) {
	        return new ChatMessage(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.session_id = source["session_id"];
	        this.role = source["role"];
	        this.content = source["content"];
	        this.reasoning_content = source["reasoning_content"];
	        this.tool_calls = source["tool_calls"];
	        this.metadata = source["metadata"];
	        this.answer_id = source["answer_id"];
	        this.created_at = source["created_at"];
	    }
	}
	export class Event {
	    session_id: string;
	    type: string;
	    data: any;
	
	    static createFrom(source: any = {}) {
	        return new Event(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.session_id = source["session_id"];
	        this.type = source["type"];
	        this.data = source["data"];
	    }
	}
	export class PasteResult {
	    kind: string;
	    text?: string;
	    files?: AttachmentInfo[];
	    rejected?: string;
	    skipped_images?: number;
	
	    static createFrom(source: any = {}) {
	        return new PasteResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.kind = source["kind"];
	        this.text = source["text"];
	        this.files = this.convertValues(source["files"], AttachmentInfo);
	        this.rejected = source["rejected"];
	        this.skipped_images = source["skipped_images"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class SessionBookmark {
	    id: string;
	    session_id: string;
	    event_key: string;
	    title: string;
	    created_at: string;
	
	    static createFrom(source: any = {}) {
	        return new SessionBookmark(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.session_id = source["session_id"];
	        this.event_key = source["event_key"];
	        this.title = source["title"];
	        this.created_at = source["created_at"];
	    }
	}
	export class WorkspaceBinding {
	    kind: string;
	    workspace_path: string;
	    worktree_name?: string;
	    branch?: string;
	
	    static createFrom(source: any = {}) {
	        return new WorkspaceBinding(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.kind = source["kind"];
	        this.workspace_path = source["workspace_path"];
	        this.worktree_name = source["worktree_name"];
	        this.branch = source["branch"];
	    }
	}
	export class SessionInfo {
	    id: string;
	    project_id: string;
	    workspace_binding?: WorkspaceBinding;
	    name: string;
	    created_at: string;
	    last_active_at: string;
	    archived: boolean;
	    pinned: boolean;
	    active: boolean;
	    total_input_tokens: number;
	    total_output_tokens: number;
	    model: string;
	    family: string;
	    fill_percent: number;
	    has_unfinished_task: boolean;
	    unfinished_task_status: string;
	    scheduled_task_id?: string;
	    scheduled_task_recurring?: boolean;
	
	    static createFrom(source: any = {}) {
	        return new SessionInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.project_id = source["project_id"];
	        this.workspace_binding = this.convertValues(source["workspace_binding"], WorkspaceBinding);
	        this.name = source["name"];
	        this.created_at = source["created_at"];
	        this.last_active_at = source["last_active_at"];
	        this.archived = source["archived"];
	        this.pinned = source["pinned"];
	        this.active = source["active"];
	        this.total_input_tokens = source["total_input_tokens"];
	        this.total_output_tokens = source["total_output_tokens"];
	        this.model = source["model"];
	        this.family = source["family"];
	        this.fill_percent = source["fill_percent"];
	        this.has_unfinished_task = source["has_unfinished_task"];
	        this.unfinished_task_status = source["unfinished_task_status"];
	        this.scheduled_task_id = source["scheduled_task_id"];
	        this.scheduled_task_recurring = source["scheduled_task_recurring"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class WorkUnitStatus {
	    step_id: string;
	    kind?: string;
	    status: string;
	    parent_id?: string;
	
	    static createFrom(source: any = {}) {
	        return new WorkUnitStatus(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.step_id = source["step_id"];
	        this.kind = source["kind"];
	        this.status = source["status"];
	        this.parent_id = source["parent_id"];
	    }
	}
	export class SessionRuntimeStatus {
	    active: boolean;
	    has_unfinished_task: boolean;
	    unfinished_task_id?: string;
	    unfinished_task_status?: string;
	    paused: boolean;
	    compacting: boolean;
	    compaction_availability?: core.CompactionAvailability[];
	    activity?: string;
	    streaming: boolean;
	    work_units?: WorkUnitStatus[];
	
	    static createFrom(source: any = {}) {
	        return new SessionRuntimeStatus(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.active = source["active"];
	        this.has_unfinished_task = source["has_unfinished_task"];
	        this.unfinished_task_id = source["unfinished_task_id"];
	        this.unfinished_task_status = source["unfinished_task_status"];
	        this.paused = source["paused"];
	        this.compacting = source["compacting"];
	        this.compaction_availability = this.convertValues(source["compaction_availability"], core.CompactionAvailability);
	        this.activity = source["activity"];
	        this.streaming = source["streaming"];
	        this.work_units = this.convertValues(source["work_units"], WorkUnitStatus);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class TerminalCommand {
	    id: number;
	    session_id: string;
	    command: string;
	    created_at: string;
	
	    static createFrom(source: any = {}) {
	        return new TerminalCommand(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.session_id = source["session_id"];
	        this.command = source["command"];
	        this.created_at = source["created_at"];
	    }
	}
	

}

export namespace sessionexport {
	
	export class Options {
	    include_images: boolean;
	    include_terminal: boolean;
	    include_bookmarks: boolean;
	    include_suggestions: boolean;
	    include_dumps: boolean;
	    include_temp: boolean;
	    include_plans: boolean;
	    include_logs: boolean;
	    include_workspace: boolean;
	
	    static createFrom(source: any = {}) {
	        return new Options(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.include_images = source["include_images"];
	        this.include_terminal = source["include_terminal"];
	        this.include_bookmarks = source["include_bookmarks"];
	        this.include_suggestions = source["include_suggestions"];
	        this.include_dumps = source["include_dumps"];
	        this.include_temp = source["include_temp"];
	        this.include_plans = source["include_plans"];
	        this.include_logs = source["include_logs"];
	        this.include_workspace = source["include_workspace"];
	    }
	}
	export class RenamedFile {
	    original: string;
	    restored: string;
	    reason: string;
	
	    static createFrom(source: any = {}) {
	        return new RenamedFile(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.original = source["original"];
	        this.restored = source["restored"];
	        this.reason = source["reason"];
	    }
	}

}

export namespace toolmanager {
	
	export class ToolSpec {
	    Name: string;
	    Version: string;
	    Type: string;
	    Description: string;
	    BinName: string;
	    ArchiveName: string;
	    ArchiveNameOverride: string;
	    BinPathInArchive: string;
	    BinPathInArchiveOverride: string;
	    PipSpec: string;
	    RequirementsLock: string;
	    PythonVersion: string;
	    URLs: Record<string, string>;
	    Checksums: Record<string, string>;
	
	    static createFrom(source: any = {}) {
	        return new ToolSpec(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.Name = source["Name"];
	        this.Version = source["Version"];
	        this.Type = source["Type"];
	        this.Description = source["Description"];
	        this.BinName = source["BinName"];
	        this.ArchiveName = source["ArchiveName"];
	        this.ArchiveNameOverride = source["ArchiveNameOverride"];
	        this.BinPathInArchive = source["BinPathInArchive"];
	        this.BinPathInArchiveOverride = source["BinPathInArchiveOverride"];
	        this.PipSpec = source["PipSpec"];
	        this.RequirementsLock = source["RequirementsLock"];
	        this.PythonVersion = source["PythonVersion"];
	        this.URLs = source["URLs"];
	        this.Checksums = source["Checksums"];
	    }
	}

}

export namespace tools {
	
	export class AskUserOption {
	    label: string;
	    value: string;
	    description?: string;
	    recommended?: number[];
	
	    static createFrom(source: any = {}) {
	        return new AskUserOption(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.label = source["label"];
	        this.value = source["value"];
	        this.description = source["description"];
	        this.recommended = source["recommended"];
	    }
	}
	export class AskUserQuestion {
	    id: string;
	    question: string;
	    options: AskUserOption[];
	    multi_select?: boolean;
	    recommended?: string[];
	
	    static createFrom(source: any = {}) {
	        return new AskUserQuestion(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.question = source["question"];
	        this.options = this.convertValues(source["options"], AskUserOption);
	        this.multi_select = source["multi_select"];
	        this.recommended = source["recommended"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}

}

export namespace vectorindex {
	
	export class SearchLegHealth {
	    OverlayDisabled: boolean;
	    OverlayReason: string;
	    CorpusDisabled: boolean;
	    CorpusReason: string;
	
	    static createFrom(source: any = {}) {
	        return new SearchLegHealth(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.OverlayDisabled = source["OverlayDisabled"];
	        this.OverlayReason = source["OverlayReason"];
	        this.CorpusDisabled = source["CorpusDisabled"];
	        this.CorpusReason = source["CorpusReason"];
	    }
	}
	export class StoreLedger {
	    generation: number;
	    chunk_records: number;
	    chunk_bytes: number;
	    chunk_orphans: number;
	    snapshot_bytes: Record<string, number>;
	    overlay_bytes: Record<string, number>;
	    snapshots: number;
	    overlays: number;
	    superseded_bytes: number;
	    total_bytes: number;
	    evicted_last_pass: number;
	    chunk_reap_skipped: boolean;
	    updated_at: string;
	
	    static createFrom(source: any = {}) {
	        return new StoreLedger(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.generation = source["generation"];
	        this.chunk_records = source["chunk_records"];
	        this.chunk_bytes = source["chunk_bytes"];
	        this.chunk_orphans = source["chunk_orphans"];
	        this.snapshot_bytes = source["snapshot_bytes"];
	        this.overlay_bytes = source["overlay_bytes"];
	        this.snapshots = source["snapshots"];
	        this.overlays = source["overlays"];
	        this.superseded_bytes = source["superseded_bytes"];
	        this.total_bytes = source["total_bytes"];
	        this.evicted_last_pass = source["evicted_last_pass"];
	        this.chunk_reap_skipped = source["chunk_reap_skipped"];
	        this.updated_at = source["updated_at"];
	    }
	}

}

export namespace workspace {
	
	export class Branch {
	    name: string;
	    is_current: boolean;
	    kind: string;
	    upstream: string;
	
	    static createFrom(source: any = {}) {
	        return new Branch(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.is_current = source["is_current"];
	        this.kind = source["kind"];
	        this.upstream = source["upstream"];
	    }
	}
	export class BranchBase {
	    ref: string;
	    label: string;
	    type: string;
	    detail: string;
	
	    static createFrom(source: any = {}) {
	        return new BranchBase(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.ref = source["ref"];
	        this.label = source["label"];
	        this.type = source["type"];
	        this.detail = source["detail"];
	    }
	}
	export class BranchInfo {
	    name: string;
	    upstream: string;
	    ahead: number;
	    behind: number;
	
	    static createFrom(source: any = {}) {
	        return new BranchInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.upstream = source["upstream"];
	        this.ahead = source["ahead"];
	        this.behind = source["behind"];
	    }
	}
	export class CommitFile {
	    status: string;
	    path: string;
	
	    static createFrom(source: any = {}) {
	        return new CommitFile(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.status = source["status"];
	        this.path = source["path"];
	    }
	}
	export class CommitStats {
	    added: number;
	    modified: number;
	    deleted: number;
	
	    static createFrom(source: any = {}) {
	        return new CommitStats(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.added = source["added"];
	        this.modified = source["modified"];
	        this.deleted = source["deleted"];
	    }
	}
	export class DiffStat {
	    added: number;
	    deleted: number;
	
	    static createFrom(source: any = {}) {
	        return new DiffStat(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.added = source["added"];
	        this.deleted = source["deleted"];
	    }
	}
	export class FileNode {
	    name: string;
	    path: string;
	    is_dir: boolean;
	    icon: string;
	    icon_color: string;
	    hidden: boolean;
	    gitignored: boolean;
	
	    static createFrom(source: any = {}) {
	        return new FileNode(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.path = source["path"];
	        this.is_dir = source["is_dir"];
	        this.icon = source["icon"];
	        this.icon_color = source["icon_color"];
	        this.hidden = source["hidden"];
	        this.gitignored = source["gitignored"];
	    }
	}
	export class GitHistoryCommit {
	    sha: string;
	    parents: string[];
	    author: string;
	    email: string;
	    date: string;
	    message: string;
	    refs: string[];
	    stats: CommitStats;
	
	    static createFrom(source: any = {}) {
	        return new GitHistoryCommit(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.sha = source["sha"];
	        this.parents = source["parents"];
	        this.author = source["author"];
	        this.email = source["email"];
	        this.date = source["date"];
	        this.message = source["message"];
	        this.refs = source["refs"];
	        this.stats = this.convertValues(source["stats"], CommitStats);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class GitHistoryPage {
	    commits: GitHistoryCommit[];
	    next_skip: number;
	    has_more: boolean;
	
	    static createFrom(source: any = {}) {
	        return new GitHistoryPage(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.commits = this.convertValues(source["commits"], GitHistoryCommit);
	        this.next_skip = source["next_skip"];
	        this.has_more = source["has_more"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class HunkDiffInfo {
	    old_start: number;
	    old_count: number;
	    new_start: number;
	    new_count: number;
	    old_change_start: number;
	    new_change_start: number;
	    staged: boolean;
	    diff: string;
	
	    static createFrom(source: any = {}) {
	        return new HunkDiffInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.old_start = source["old_start"];
	        this.old_count = source["old_count"];
	        this.new_start = source["new_start"];
	        this.new_count = source["new_count"];
	        this.old_change_start = source["old_change_start"];
	        this.new_change_start = source["new_change_start"];
	        this.staged = source["staged"];
	        this.diff = source["diff"];
	    }
	}
	export class MergeRebaseState {
	    is_merging: boolean;
	    is_rebasing: boolean;
	
	    static createFrom(source: any = {}) {
	        return new MergeRebaseState(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.is_merging = source["is_merging"];
	        this.is_rebasing = source["is_rebasing"];
	    }
	}
	export class ReviewHunk {
	    raw: string;
	    old_start: number;
	    old_count: number;
	    new_start: number;
	    new_count: number;
	
	    static createFrom(source: any = {}) {
	        return new ReviewHunk(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.raw = source["raw"];
	        this.old_start = source["old_start"];
	        this.old_count = source["old_count"];
	        this.new_start = source["new_start"];
	        this.new_count = source["new_count"];
	    }
	}
	export class ReviewFileDiff {
	    path: string;
	    old_path?: string;
	    hunks: ReviewHunk[];
	
	    static createFrom(source: any = {}) {
	        return new ReviewFileDiff(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.path = source["path"];
	        this.old_path = source["old_path"];
	        this.hunks = this.convertValues(source["hunks"], ReviewHunk);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class StashEntry {
	    index: number;
	    message: string;
	
	    static createFrom(source: any = {}) {
	        return new StashEntry(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.index = source["index"];
	        this.message = source["message"];
	    }
	}

}

