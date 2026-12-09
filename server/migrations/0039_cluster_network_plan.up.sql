-- CloudManager: the segmentation wizard's network plan per cluster
-- (environment, VLANs and subnets of the DMZ, backend, backup and
-- management segments, per-server backup addresses). Documentation and
-- input for generated config; the addresses RMMagic enforces stay in
-- cloud_servers.private_address and cloud_clusters.proxy_vip.
ALTER TABLE cloud_clusters
    ADD COLUMN network_plan jsonb NOT NULL DEFAULT '{}';
