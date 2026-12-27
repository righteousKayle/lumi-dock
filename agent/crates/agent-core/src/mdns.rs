use mdns_sd::{ServiceDaemon, ServiceEvent};
use serde::{Deserialize, Serialize};
use std::collections::HashMap;
use std::time::{Duration, Instant};

pub const SERVICE_TYPE: &str = "_lumidock._tcp.local.";

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct DiscoveredHub {
    pub instance_name: String,
    pub hub_id: String,
    pub url: String,
    pub scheme: String,
    pub fingerprint: String,
}

pub fn discover_hubs(timeout: Duration) -> Vec<DiscoveredHub> {
    let Ok(mdns) = ServiceDaemon::new() else {
        return vec![];
    };
    let Ok(receiver) = mdns.browse(SERVICE_TYPE) else {
        let _ = mdns.shutdown();
        return vec![];
    };

    let deadline = Instant::now() + timeout;
    let mut found: HashMap<String, DiscoveredHub> = HashMap::new();

    while Instant::now() < deadline {
        let remain = deadline.saturating_duration_since(Instant::now());
        match receiver.recv_timeout(remain.min(Duration::from_millis(200))) {
            Ok(ServiceEvent::ServiceResolved(info)) => {
                let props = info.get_properties();
                let hub_id = props
                    .get_property_val_str("hubId")
                    .unwrap_or("")
                    .to_string();
                let scheme = props
                    .get_property_val_str("scheme")
                    .unwrap_or("https")
                    .to_string();
                let fp = props.get_property_val_str("fp").unwrap_or("").to_string();
                let port = info.get_port();
                if let Some(ip) = info.get_addresses_v4().into_iter().next() {
                    let url = format!("{}://{}:{}", scheme, ip, port);
                    let key = if hub_id.is_empty() {
                        url.clone()
                    } else {
                        hub_id.clone()
                    };
                    found.insert(
                        key,
                        DiscoveredHub {
                            instance_name: info.get_fullname().to_string(),
                            hub_id,
                            url,
                            scheme,
                            fingerprint: fp,
                        },
                    );
                }
            }
            Ok(_) => {}
            Err(_) => {}
        }
    }

    let _ = mdns.shutdown();
    found.into_values().collect()
}
