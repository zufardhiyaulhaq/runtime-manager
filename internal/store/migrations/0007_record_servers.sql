-- record_servers now stays filled after READY: it is the proof of which ArgoCD
-- records runtime-manager made. A cluster that was onboarded before this has
-- an empty list, and one record that runtime-manager made: the one at its
-- server. An adopted cluster has no such record. An ONBOARDING cluster has its
-- list from migration 0006, and an empty one there means "made no record".
UPDATE clusters SET record_servers = ARRAY[rtrim(argocd_endpoint->>'server', '/')]
    WHERE origin = 'onboarded' AND state IN ('READY', 'OFFBOARDING') AND record_servers = '{}'
        AND rtrim(argocd_endpoint->>'server', '/') <> '';
