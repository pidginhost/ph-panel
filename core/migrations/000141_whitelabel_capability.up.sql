UPDATE plans SET apps_enabled = array_append(apps_enabled, 'feature:whitelabel') WHERE NOT ('feature:whitelabel' = ANY(apps_enabled));
